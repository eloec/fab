package build_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/build"
)

// scaffoldFoundry writes a minimal foundry tree: two layers (one providing a
// Go-importable service) and one assembly referencing it.
func scaffoldFoundry(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"layers/meta-elo/layer.yaml": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-elo, version: 1.0.0 }
spec:
  type: schema
`,
		"layers/meta-marine/layer.yaml": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-marine, version: 1.0.0 }
spec:
  type: service
  dependsOn:
    - { name: meta-elo, version: ">=1.0.0" }
  provides:
    services:
      - name: AISService
        proto: idl/proto/marine/v1/ais_service.proto
        impl: github.com/acme/meta-marine/ais
        language: go
`,
		"assemblies/core-services.yaml": `apiVersion: fab/v1
kind: Assembly
metadata: { name: core-services }
spec:
  type: grpc-server
  services:
    - { layer: meta-marine, service: AISService }
  port: 50051
`,
	}
	for rel, body := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// countingCompiler is the fake SchemaCompiler — counts invocations so tests
// can prove the sstate cache short-circuits step 3.
type countingCompiler struct{ calls int }

func (c *countingCompiler) fn() build.SchemaCompiler {
	return func(string) error { c.calls++; return nil }
}

func testOptions(root string, sc build.SchemaCompiler) build.Options {
	return build.Options{
		Root:   root,
		Mode:   build.ModeDev,
		Schema: sc,
		Exec:   func(dir, name string, args ...string) error { return nil },
		LookPath: func(file string) (string, error) {
			return "", errors.New(file + " not on PATH")
		},
	}
}

// TestBuildAssemblySStateMissThenHit covers elo_build.md §11 with the cache
// from elo_layers.md §13: first build runs every step and stores outputs;
// second build hits the cache, restores outputs, and skips the compiler.
func TestBuildAssemblySStateMissThenHit(t *testing.T) {
	root := scaffoldFoundry(t)
	compiler := &countingCompiler{}
	opts := testOptions(root, compiler.fn())

	// Run 1 — cache miss: everything runs.
	res, err := build.BuildAssembly(opts, "core-services")
	if err != nil {
		t.Fatal(err)
	}
	if res.CacheHit {
		t.Error("first build must miss the cache")
	}
	if compiler.calls != 1 {
		t.Errorf("schema compiler calls = %d want 1", compiler.calls)
	}
	mainPath := filepath.Join(root, "gen/assemblies/core_services/main.go")
	mainBody, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mainBody), `_ "github.com/acme/meta-marine/ais"`) {
		t.Errorf("entrypoint missing service import:\n%s", mainBody)
	}
	for _, rel := range res.Outputs {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Errorf("output %s missing: %v", rel, err)
		}
	}

	// Wipe the generated outputs, rebuild — the cache must restore them
	// without re-running the compiler.
	if err := os.RemoveAll(filepath.Join(root, "gen")); err != nil {
		t.Fatal(err)
	}
	res2, err := build.BuildAssembly(opts, "core-services")
	if err != nil {
		t.Fatal(err)
	}
	if !res2.CacheHit {
		t.Error("second build must hit the cache")
	}
	if compiler.calls != 1 {
		t.Errorf("schema compiler ran on a cache hit: calls = %d", compiler.calls)
	}
	if _, err := os.Stat(mainPath); err != nil {
		t.Errorf("cache hit did not restore main.go: %v", err)
	}

	// Changing a layer input invalidates the key — fresh miss.
	layerPath := filepath.Join(root, "layers/meta-marine/layer.yaml")
	body, err := os.ReadFile(layerPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layerPath, append(body, []byte("# touched\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	res3, err := build.BuildAssembly(opts, "core-services")
	if err != nil {
		t.Fatal(err)
	}
	if res3.CacheHit {
		t.Error("changed layer input must miss the cache")
	}
	if compiler.calls != 2 {
		t.Errorf("schema compiler calls = %d want 2", compiler.calls)
	}
	if res3.CacheKey == res.CacheKey {
		t.Error("cache key did not change with layer mutation")
	}
}

func TestBuildAssemblyUnknownAssembly(t *testing.T) {
	root := scaffoldFoundry(t)
	_, err := build.BuildAssembly(testOptions(root, nil), "ghost")
	var be *build.Error
	if !errors.As(err, &be) || be.Code != "UNKNOWN_ASSEMBLY" {
		t.Fatalf("want UNKNOWN_ASSEMBLY, got %v", err)
	}
}

func TestBuildAssemblyMissingLayerDependency(t *testing.T) {
	root := scaffoldFoundry(t)
	bad := `apiVersion: fab/v1
kind: Assembly
metadata: { name: bad }
spec:
  type: grpc-server
  services:
    - { layer: meta-billing, service: BillingService }
`
	if err := os.WriteFile(filepath.Join(root, "assemblies/bad.yaml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := build.BuildAssembly(testOptions(root, nil), "bad")
	var be *build.Error
	if !errors.As(err, &be) || be.Code != "MISSING_LAYER_DEPENDENCY" {
		t.Fatalf("want MISSING_LAYER_DEPENDENCY, got %v", err)
	}
	if be.FixCommand != "fab layer add meta-billing" {
		t.Errorf("fix command: %s", be.FixCommand)
	}
}

func TestBuildAssemblyUnknownService(t *testing.T) {
	root := scaffoldFoundry(t)
	bad := `apiVersion: fab/v1
kind: Assembly
metadata: { name: bad-svc }
spec:
  type: grpc-server
  services:
    - { layer: meta-marine, service: GhostService }
`
	if err := os.WriteFile(filepath.Join(root, "assemblies/bad-svc.yaml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := build.BuildAssembly(testOptions(root, nil), "bad-svc")
	var be *build.Error
	if !errors.As(err, &be) || be.Code != "UNKNOWN_SERVICE" {
		t.Fatalf("want UNKNOWN_SERVICE, got %v", err)
	}
}

// TestBuildAssemblyPushNeedsDocker — --push without docker on PATH is a
// structured error with a fix, not a raw exec failure.
func TestBuildAssemblyPushNeedsDocker(t *testing.T) {
	root := scaffoldFoundry(t)
	opts := testOptions(root, nil)
	opts.Push = true // LookPath stub reports nothing on PATH
	_, err := build.BuildAssembly(opts, "core-services")
	var be *build.Error
	if !errors.As(err, &be) || be.Code != "DOCKER_NOT_FOUND" {
		t.Fatalf("want DOCKER_NOT_FOUND, got %v", err)
	}
	if be.FixDescription == "" {
		t.Error("DOCKER_NOT_FOUND must carry a fix description")
	}
}

// TestBuildAssemblyGoBuildRunsWhenModulePresent: a layer with packages/go
// containing a go.mod triggers the injected exec.
func TestBuildAssemblyGoBuildRunsWhenModulePresent(t *testing.T) {
	root := scaffoldFoundry(t)
	modDir := filepath.Join(root, "layers/meta-marine/packages/go/ais")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "go.mod"), []byte("module github.com/acme/meta-marine/ais\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var ran [][]string
	opts := build.Options{
		Root: root,
		Mode: build.ModeDev,
		Exec: func(dir, name string, args ...string) error {
			ran = append(ran, append([]string{dir, name}, args...))
			return nil
		},
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
	}
	res, err := build.BuildAssembly(opts, "core-services")
	if err != nil {
		t.Fatal(err)
	}
	if len(ran) != 1 || ran[0][1] != "go" || ran[0][2] != "build" || ran[0][0] != modDir {
		t.Fatalf("expected one `go build ./...` in %s, got %v", modDir, ran)
	}
	found := false
	for _, s := range res.Steps {
		if s.Name == "layer:meta-marine" && s.Status == "ran" {
			found = true
		}
	}
	if !found {
		t.Errorf("layer step not marked ran: %+v", res.Steps)
	}
}
