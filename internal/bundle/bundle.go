// Package bundle clones the upstream layer bundle described in
// .claude/plans/genesis/elo_init.md §4 into the foundry's .fab/cache directory.
//
// Phase 1 (current) shells out to `git` for the clone — go-git can be wired in
// later without changing the call sites here. The Phase 2 transition
// (registry archive download) is encapsulated by Cloner.Clone, so callers
// remain unchanged across phases (elo_init.md §13).
package bundle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Cloner fetches the bundle into .fab/cache/. Implementations provide either
// git clone (Phase 1) or registry archive download (Phase 2).
type Cloner interface {
	Clone(ctx context.Context, url, ref, destination string) (gitRef, digest string, err error)
}

// GitCloner clones via the system `git` binary.
type GitCloner struct{}

// Clone runs `git clone --depth 1 --branch <ref> <url> <destination>` and
// resolves the exact SHA via `git rev-parse HEAD`. The digest returned is a
// sha256 of "<url>:<gitRef>" — a stable identifier that survives the absence
// of a registry archive in Phase 1.
func (GitCloner) Clone(ctx context.Context, url, ref, destination string) (string, string, error) {
	if url == "" {
		return "", "", errors.New("bundle url is empty")
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return "", "", fmt.Errorf("ensure cache parent: %w", err)
	}
	if exists(destination) {
		// Idempotency: if the cache directory exists, trust it. fab sync is
		// supposed to re-validate against foundry.lock; here we just clone.
		gitRef, _ := readHead(ctx, destination)
		return gitRef, hashRef(url, gitRef), nil
	}

	args := []string{"clone", "--quiet"}
	if ref != "" {
		// Allow ref to be a branch or tag. Depth 1 makes the clone fast.
		args = append(args, "--depth", "1", "--branch", ref)
	}
	args = append(args, url, destination)

	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdout = os.Stderr // intentional: surface progress on stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", "", fmt.Errorf("git clone %s: %w", url, err)
	}

	gitRef, err := readHead(ctx, destination)
	if err != nil {
		return "", "", err
	}
	return gitRef, hashRef(url, gitRef), nil
}

func readHead(ctx context.Context, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func hashRef(url, gitRef string) string {
	sum := sha256.Sum256([]byte(url + ":" + gitRef))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// CacheDir is the deterministic cache subdirectory for a bundle clone:
// .fab/cache/foundry-<short-sha>/. The short SHA shows up in symlink targets,
// so a foundry can host multiple bundles in flight without collisions.
func CacheDir(root, gitRef string) string {
	short := gitRef
	if len(short) > 7 {
		short = short[:7]
	}
	return filepath.Join(root, ".fab", "cache", "foundry-"+short)
}

// MockCloner is a Cloner used in tests. It writes a tiny layer tree to
// destination so SymlinkLayers has something to link.
type MockCloner struct {
	Layers []string // layer names to materialize under destination/layers/
}

// Clone writes empty layer.yaml stubs into destination/layers/<layer>/.
func (m MockCloner) Clone(_ context.Context, url, _ , destination string) (string, string, error) {
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return "", "", err
	}
	for _, l := range m.Layers {
		dir := filepath.Join(destination, "layers", l)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", "", err
		}
		stub := "apiVersion: fab/v1\nkind: Layer\nmetadata:\n  name: " + l + "\n  origin: upstream\nspec:\n  dependsOn: []\n"
		if err := os.WriteFile(filepath.Join(dir, "layer.yaml"), []byte(stub), 0o644); err != nil {
			return "", "", err
		}
	}
	gitRef := "0000000000000000000000000000000000000000"
	return gitRef, hashRef(url, gitRef), nil
}
