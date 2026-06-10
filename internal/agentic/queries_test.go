package agentic_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/agentic"
	"github.com/fab-oss/foundry/internal/build"
	"github.com/fab-oss/foundry/internal/layer"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const marineAssembly = `apiVersion: fab/v1
kind: Assembly
metadata: { name: marine-api }
spec:
  type: grpc-server
  services:
    - { layer: meta-marine, service: VesselService }
    - { layer: meta-marine, service: VoyageService }
  workers:
    - { layer: meta-marine, worker: position-consumer }
  functions:
    - { layer: meta-marine, function: calculate_risk_score }
`

const opsAssembly = `apiVersion: fab/v1
kind: Assembly
metadata: { name: ops }
spec:
  type: worker
  workers:
    - { layer: meta-devops, worker: janitor }
`

// TestAssembliesTopology covers `mcp: assemblies.topology()` (elo_agentic.md §2).
func TestAssembliesTopology(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "assemblies", "marine-api.yaml"), marineAssembly)
	writeFile(t, filepath.Join(root, "assemblies", "ops.yaml"), opsAssembly)
	// Stray non-assembly YAML must be tolerated.
	writeFile(t, filepath.Join(root, "assemblies", "notes.yaml"), "kind: Note\n")

	s := &agentic.Server{Root: root}
	topo, err := s.AssembliesTopology()
	if err != nil {
		t.Fatal(err)
	}
	if len(topo) != 2 {
		t.Fatalf("got %d assemblies, want 2: %+v", len(topo), topo)
	}
	if topo[0].Name != "marine-api" || topo[0].Type != "grpc-server" {
		t.Errorf("first: %+v", topo[0])
	}
	if len(topo[0].Services) != 2 || topo[0].Services[0] != "VesselService" {
		t.Errorf("services: %v", topo[0].Services)
	}
	if len(topo[0].Workers) != 1 || len(topo[0].Functions) != 1 {
		t.Errorf("workers/functions: %v %v", topo[0].Workers, topo[0].Functions)
	}
}

func TestAssembliesContains(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "assemblies", "marine-api.yaml"), marineAssembly)
	writeFile(t, filepath.Join(root, "assemblies", "ops.yaml"), opsAssembly)

	s := &agentic.Server{Root: root}
	cases := []struct {
		needle string
		want   []string
	}{
		{"VesselService", []string{"marine-api"}},
		{"janitor", []string{"ops"}},
		{"calculate_risk_score", []string{"marine-api"}},
		{"absent", nil},
	}
	for _, tc := range cases {
		got, err := s.AssembliesContains(tc.needle)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(tc.want) {
			t.Errorf("contains(%s) = %v want %v", tc.needle, got, tc.want)
			continue
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Errorf("contains(%s)[%d] = %s want %s", tc.needle, i, got[i], tc.want[i])
			}
		}
	}
}

// TestBuildStatus covers `mcp: build.status()` — all layers stale without an
// sstate dir; cached after a hit is stored for the layer's content hash.
func TestBuildStatus(t *testing.T) {
	root := t.TempDir()
	layerDir := filepath.Join(root, "layers", "meta-x")
	writeFile(t, filepath.Join(layerDir, "layer.yaml"),
		"apiVersion: fab/v1\nkind: Layer\nmetadata: { name: meta-x, version: 1.0.0 }\nspec: {}\n")

	plan := &layer.Plan{Order: []*layer.Manifest{
		{Metadata: layer.ManifestMeta{Name: "meta-x", Version: "1.0.0"}},
	}}
	s := &agentic.Server{Root: root, Plan: plan}

	// No .fab/sstate yet → everything reports needs-build.
	st := s.BuildStatus()
	if len(st) != 1 || !st[0].Stale || st[0].Reason != "needs-build" {
		t.Fatalf("pre-build status: %+v", st)
	}

	// Store an sstate entry under the layer's current content key → cached.
	inputs := []string{filepath.Join(layerDir, "layer.yaml")}
	key := build.Key("meta-x", "1.0.0", inputs)
	if err := (build.SState{Root: root}).Store(key, map[string][]byte{"out": []byte("x")}); err != nil {
		t.Fatal(err)
	}
	st = s.BuildStatus()
	if st[0].Stale || st[0].Reason != "cached" {
		t.Fatalf("post-store status: %+v", st)
	}

	// Editing the layer changes the content hash → stale again.
	writeFile(t, filepath.Join(layerDir, "layer.yaml"),
		"apiVersion: fab/v1\nkind: Layer\nmetadata: { name: meta-x, version: 1.0.0 }\nspec: { type: schema }\n")
	st = s.BuildStatus()
	if !st[0].Stale {
		t.Fatalf("edited layer should be stale: %+v", st)
	}
}

func TestBuildErrors(t *testing.T) {
	root := t.TempDir()
	s := &agentic.Server{Root: root}

	// Absent file → empty, no error.
	errs, err := s.BuildErrors()
	if err != nil || len(errs) != 0 {
		t.Fatalf("absent file: %v %v", errs, err)
	}

	// Bare array shape.
	writeFile(t, filepath.Join(root, ".fab", "last-build-errors.json"),
		`[{"code":"MISSING_LAYER_DEPENDENCY","message":"app needs meta-events","fix":{"command":"fab layer add meta-events"}}]`)
	errs, err = s.BuildErrors()
	if err != nil || len(errs) != 1 {
		t.Fatalf("bare array: %v %v", errs, err)
	}
	if errs[0].Code != "MISSING_LAYER_DEPENDENCY" || errs[0].Fix == nil || errs[0].Fix.Command != "fab layer add meta-events" {
		t.Errorf("parsed error: %+v", errs[0])
	}

	// Envelope shape.
	writeFile(t, filepath.Join(root, ".fab", "last-build-errors.json"),
		`{"status":"error","errors":[{"code":"X","message":"m"}]}`)
	errs, err = s.BuildErrors()
	if err != nil || len(errs) != 1 || errs[0].Code != "X" {
		t.Fatalf("envelope: %v %v", errs, err)
	}
}

func TestScaffoldAssemblyCLAUDEMD(t *testing.T) {
	body := agentic.ScaffoldAssemblyCLAUDEMD("core-services", []string{"UserService", "AuthService"}, "")
	for _, want := range []string{"# assembly: core-services", "## Composition", "- UserService", "## Topology rationale", "## Do not"} {
		if !strings.Contains(body, want) {
			t.Errorf("CLAUDE.md missing %q", want)
		}
	}
}
