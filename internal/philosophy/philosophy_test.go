package philosophy_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fab-oss/foundry/internal/philosophy"
)

func TestCatalogContainsAllCanonicalAxioms(t *testing.T) {
	c := philosophy.Default()
	got := map[string]bool{}
	for _, a := range c.Axioms() {
		got[a.ID] = true
	}
	for _, want := range []string{"A1", "A2", "A3", "A4", "A5", "A6", "A7", "A8", "A9", "A10", "A11", "A12"} {
		if !got[want] {
			t.Errorf("missing axiom %s", want)
		}
	}
}

func TestRegisterCheckUnknownPanics(t *testing.T) {
	c := philosophy.NewCatalog()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic for unknown axiom ID")
		}
	}()
	c.RegisterCheck("Z99", func(string) []philosophy.Finding { return nil })
}

func TestGitignoreCheckFlagsMissingFabExclude(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("dist/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	findings := philosophy.Default().RunAll(root)
	saw := false
	for _, f := range findings {
		if f.AxiomID == "A8" {
			saw = true
		}
	}
	if !saw {
		t.Fatal("expected an A8 finding for missing .fab/ in .gitignore")
	}
}

func TestGitignoreCheckIsSilentWhenFabExcluded(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".fab/\ndist/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range philosophy.Default().RunAll(root) {
		if f.AxiomID == "A8" {
			t.Errorf("unexpected A8 finding when .fab/ is excluded: %+v", f)
		}
	}
}
