package foundry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fab-oss/foundry/internal/bundle"
	"github.com/fab-oss/foundry/internal/version"
)

// versionCheckBundleCompatible aliases version.CheckBundleCompatible so the
// dependency on the version package is colocated with its sole call site —
// keeps the import graph easy to scan.
var versionCheckBundleCompatible = version.CheckBundleCompatible

// DefaultBundleURL is the upstream bundle repo. A consumer can override it in
// foundry.lock (and `fab init` will write whichever URL was provided).
const DefaultBundleURL = "https://github.com/fab-oss/foundry.git"

// Syncer drives the `fab sync` command described in elo_init.md §5.
//
// Steps performed:
//
//	1. Clone the bundle into .fab/cache/foundry-<sha>/ via Cloner.
//	2. For every official layer in the manifest, create a symlink
//	   layers/<name> -> ../.fab/cache/foundry-<sha>/layers/<name>.
//	3. Update foundry.lock with the resolved bundle pin.
//
// The sparse-checkout step described in the doc is conceptually correct but
// `git clone --depth 1` is sufficient for the prototype. We can add
// `git sparse-checkout` later without changing this contract.
type Syncer struct {
	Root    string         // foundry root directory
	Cloner  bundle.Cloner  // injected so tests use MockCloner
	URL     string         // override DefaultBundleURL (optional)
	Ref     string         // override bundle tag (optional)
}

// Run executes a sync against the manifest already on disk.
func (s Syncer) Run(ctx context.Context) (*Lock, error) {
	url := s.URL
	if url == "" {
		url = DefaultBundleURL
	}
	if s.Cloner == nil {
		// file:// URLs and absolute filesystem paths route to PathCloner so
		// callers can stage a bundle on disk without publishing a git remote.
		// Anything else (https://, git://, ssh://, …) goes to GitCloner.
		if strings.HasPrefix(url, "file://") || strings.HasPrefix(url, "/") {
			s.Cloner = bundle.PathCloner{}
		} else {
			s.Cloner = bundle.GitCloner{}
		}
	}
	manifest, err := LoadManifest(filepath.Join(s.Root, ManifestFile))
	if err != nil {
		return nil, err
	}

	ref := s.Ref

	// gaps.md raised the question of CLI ↔ bundle version compatibility.
	// We answer it here: if the caller pinned a ref that looks like a
	// semver (e.g. "v1.2.0"), validate it falls inside the CLI's supported
	// range before doing the clone. Anything else (branch names, SHAs)
	// passes — the strict check only applies to declared release tags.
	if v := strings.TrimPrefix(ref, "v"); strings.Count(v, ".") == 2 {
		if err := versionCheckBundleCompatible(v); err != nil {
			return nil, err
		}
	}

	gitRef, digest, err := s.Cloner.Clone(ctx, url, ref, bundle.CacheDir(s.Root, "pending"))
	if err != nil {
		return nil, fmt.Errorf("clone bundle: %w", err)
	}

	// Re-locate the cache dir under the resolved SHA so subsequent syncs are
	// content-addressed. We rename pending → final.
	finalCache := bundle.CacheDir(s.Root, gitRef)
	pending := bundle.CacheDir(s.Root, "pending")
	if pending != finalCache {
		_ = os.RemoveAll(finalCache)
		if err := os.Rename(pending, finalCache); err != nil {
			return nil, fmt.Errorf("rename cache: %w", err)
		}
	}

	// Create symlinks for every active official layer.
	bundleLayers := make([]BundleLayer, 0, len(manifest.Spec.Layers))
	for _, l := range manifest.Spec.Layers {
		linkPath := filepath.Join(s.Root, "layers", l.Name)
		target := filepath.Join(finalCache, "layers", l.Name)
		if _, err := os.Stat(target); err != nil {
			return nil, fmt.Errorf("layer %q not found in bundle %s: %w", l.Name, gitRef, err)
		}
		if err := replaceSymlink(target, linkPath); err != nil {
			return nil, err
		}
		bundleLayers = append(bundleLayers, BundleLayer{Name: l.Name, Version: l.Version})
	}

	lock := &Lock{
		Bundle: &BundlePin{
			URL:    url,
			Ref:    ref,
			GitRef: gitRef,
			Digest: digest,
			Layers: bundleLayers,
		},
	}
	if err := lock.Save(filepath.Join(s.Root, LockFile)); err != nil {
		return nil, err
	}
	return lock, nil
}

// replaceSymlink atomically replaces (or creates) a symlink at link pointing to target.
func replaceSymlink(target, link string) error {
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	// Refuse to overwrite a real directory — that would be a local layer.
	if info, err := os.Lstat(link); err == nil {
		if info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
			return fmt.Errorf("%s is a directory, not a symlink — refusing to overwrite local layer", link)
		}
		if err := os.Remove(link); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	// Use a relative path so the symlink is portable across machines.
	rel, err := filepath.Rel(filepath.Dir(link), target)
	if err != nil {
		rel = target
	}
	return os.Symlink(rel, link)
}
