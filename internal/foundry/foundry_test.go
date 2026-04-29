package foundry_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/fab-oss/foundry/internal/bundle"
	"github.com/fab-oss/foundry/internal/foundry"
)

func TestScaffoldCreatesExpectedTree(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "acme-corp")
	if err := foundry.Scaffold(target, "acme-corp"); err != nil {
		t.Fatalf("scaffold: %v", err)
	}
	for _, want := range []string{
		"foundry.yaml", "foundry.lock", ".gitignore", "CLAUDE.md", "justfile",
		"layers", "schema/objects", "apps", "assemblies", "deployments",
	} {
		if _, err := os.Stat(filepath.Join(target, want)); err != nil {
			t.Errorf("missing scaffolded entry %q: %v", want, err)
		}
	}
}

func TestManifestRoundTrip(t *testing.T) {
	root := t.TempDir()
	if err := foundry.Scaffold(root, "rt"); err != nil {
		t.Fatal(err)
	}
	m, err := foundry.LoadManifest(filepath.Join(root, foundry.ManifestFile))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if m.Metadata.Name != "rt" {
		t.Errorf("name: got %q want rt", m.Metadata.Name)
	}
	// meta-elo must be present per Validate()
	got := m.LayerNames()
	if len(got) == 0 || got[0] != "meta-elo" {
		t.Errorf("meta-elo missing from default manifest: %v", got)
	}
}

func TestValidateRejectsMissingMetaElo(t *testing.T) {
	m := foundry.Default("x")
	m.Spec.Layers = m.Spec.Layers[:0]
	if err := m.Validate(); err == nil {
		t.Fatal("expected validation error when meta-elo is absent")
	}
}

// TestSyncWithMockBundle exercises the sync flow end-to-end without a real
// network or git binary, using bundle.MockCloner.
func TestSyncWithMockBundle(t *testing.T) {
	root := t.TempDir()
	if err := foundry.Scaffold(root, "mock"); err != nil {
		t.Fatal(err)
	}
	cloner := bundle.MockCloner{Layers: []string{"meta-elo", "meta-core"}}

	lock, err := foundry.Syncer{
		Root:   root,
		Cloner: cloner,
		URL:    "https://example.invalid/foundry.git",
		Ref:    "v0.0.0",
	}.Run(context.Background())
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if lock.Bundle == nil || lock.Bundle.GitRef == "" {
		t.Fatal("expected bundle pin to be populated")
	}
	for _, name := range []string{"meta-elo", "meta-core"} {
		link := filepath.Join(root, "layers", name)
		info, err := os.Lstat(link)
		if err != nil {
			t.Fatalf("missing symlink %s: %v", link, err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s is not a symlink", link)
		}
	}
}
