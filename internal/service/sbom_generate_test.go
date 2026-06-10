package service_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/service"
)

func sbomInput() service.GenerateInput {
	return service.GenerateInput{
		Version: "1.3.0",
		GitRef:  "179a9f6",
		Foundry: &foundry.Manifest{
			APIVersion: "fab/v1", Kind: "Foundry",
			Metadata: foundry.ManifestMetadata{Name: "acme"},
			Spec: foundry.ManifestSpec{
				Adapters: map[string]string{"registry": "ecr.aws"},
				Layers: []foundry.LayerSelection{
					{Name: "meta-elo", Version: ">=1.0.0"},
				},
			},
		},
		Lock: &foundry.Lock{
			Bundle: &foundry.BundlePin{
				URL: "https://github.com/fab-oss/foundry.git",
				Layers: []foundry.BundleLayer{
					{Name: "meta-marine", Version: "1.0.0", Digest: "sha256:def"},
					{Name: "meta-elo", Version: "1.0.3", Digest: "sha256:abc"},
				},
			},
			Local: []foundry.LocalLayer{
				{Name: "meta-custom", Path: "layers/meta-custom", Digest: "sha256:pqr"},
			},
		},
		Assemblies: []*service.Assembly{
			{
				APIVersion: "fab/v1", Kind: "Assembly",
				Metadata: service.AssemblyMeta{Name: "core-services"},
				Spec: service.AssemblySpec{
					Type: service.AssemblyGRPCServer,
					Services: []service.AssemblyMember{
						{Layer: "meta-marine", Service: "AISService"},
					},
				},
			},
		},
		Ontology: &service.SBOMOntology{Name: "acme-corp", Version: "1.3.0", Digest: "sha256:mno"},
		Clock:    func() time.Time { return time.Date(2026, 3, 15, 14, 0, 0, 0, time.UTC) },
	}
}

// TestSBOMGenerateShape covers the elo_services.md §11 file: dist/sbom-v<v>.yaml
// with metadata, layers (version+digest), assemblies (image+contains), and the
// ontology block.
func TestSBOMGenerateShape(t *testing.T) {
	root := t.TempDir()
	path, sbom, err := service.Generate(root, sbomInput())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "dist", "sbom-v1.3.0.yaml"); path != want {
		t.Errorf("path = %s want %s", path, want)
	}
	if sbom.Kind != "SBOM" || sbom.Metadata.Version != "1.3.0" {
		t.Errorf("sbom header: %+v", sbom.Metadata)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	for _, want := range []string{
		"# GENERATED",
		"kind: SBOM",
		"version: 1.3.0",
		"git_ref: 179a9f6",
		"signed_at: 2026-03-15T14:00:00Z",
		"name: meta-elo",
		"digest: sha256:abc",
		"image: ecr.aws/acme/core-services:1.3.0",
		"layer: meta-marine",
		"service: AISService",
		"name: acme-corp",
		"digest: sha256:mno",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("sbom missing %q:\n%s", want, body)
		}
	}
	// Deterministic ordering: layers sorted by name (custom < elo < marine).
	if !(strings.Index(body, "meta-custom") < strings.Index(body, "meta-elo") &&
		strings.Index(body, "meta-elo") < strings.Index(body, "meta-marine")) {
		t.Errorf("layers not sorted:\n%s", body)
	}
}

// TestSBOMGenerateDeterminism: same inputs + same clock → byte-identical files.
func TestSBOMGenerateDeterminism(t *testing.T) {
	rootA, rootB := t.TempDir(), t.TempDir()
	pathA, _, err := service.Generate(rootA, sbomInput())
	if err != nil {
		t.Fatal(err)
	}
	pathB, _, err := service.Generate(rootB, sbomInput())
	if err != nil {
		t.Fatal(err)
	}
	a, err := os.ReadFile(pathA)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(pathB)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Errorf("SBOM bytes differ between runs:\n%s\n---\n%s", a, b)
	}
}
