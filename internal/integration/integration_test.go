// Package integration runs end-to-end smoke tests that exercise multiple
// packages together. They pick up regressions a single-package unit test
// cannot: a wrong type at the layer ↔ ontology boundary, a missing
// integration between layer composition and OSDK generation, etc.
//
// These tests are still fast (sub-second). The "real provider" tests called
// out in elo_testing.md §6 are not exercised here — they require LocalStack.
package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/app"
	"github.com/fab-oss/foundry/internal/bundle"
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/osdk"
)

// TestEndToEndScaffoldSyncResolveBuild is the smoke test that ties every
// step from elo_init.md through elo_apps.md together: scaffold a foundry,
// sync against a mock bundle, resolve the layer graph, compose an ontology
// snapshot, generate an OSDK, and build infra.
func TestEndToEndScaffoldSyncResolveBuild(t *testing.T) {
	root := filepath.Join(t.TempDir(), "acme")

	// 1. Scaffold the foundry.
	if err := foundry.Scaffold(root, "acme"); err != nil {
		t.Fatalf("scaffold: %v", err)
	}

	// 2. Sync against a mock bundle that ships meta-elo and meta-core, plus
	// a tiny layer.yaml + schema/ for meta-core.
	cloner := bundle.MockCloner{Layers: []string{"meta-elo", "meta-core"}}
	if _, err := (foundry.Syncer{Root: root, Cloner: cloner, URL: "https://example.invalid/foundry.git"}).Run(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}

	// Inject a tiny ObjectType into meta-core so composition has something
	// non-trivial to merge. The cloner's stub layer.yaml has no schema/.
	link := filepath.Join(root, "layers", "meta-core")
	real, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatalf("eval symlink: %v", err)
	}
	must(t, filepath.Join(real, "schema/objects/customer.yaml"), `apiVersion: fab/v1
kind: ObjectType
metadata: { name: Customer }
spec:
  primaryKey: id
  properties:
    - { name: id, type: string }
    - { name: email, type: string }
`)

	// 3. Resolve the layer graph.
	plan, err := layer.Resolver{Root: root}.Resolve()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(plan.Order) != 2 {
		t.Fatalf("plan size: got %d want 2", len(plan.Order))
	}

	// 4. Compose the ontology snapshot.
	snap, err := (layer.Composer{Root: root}).ComposePlan(plan, "acme", "1.0.0")
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	if len(snap.ObjectTypes) != 1 || snap.ObjectTypes[0].Metadata.Name != "Customer" {
		t.Fatalf("snapshot ObjectTypes: %+v", snap.ObjectTypes)
	}

	// 5. Author an app + generate its OSDK.
	appDir := filepath.Join(root, "apps", "portal")
	must(t, filepath.Join(appDir, "app.yaml"), `apiVersion: fab/v1
kind: App
metadata: { name: portal }
spec:
  binds:
    reads: [Customer]
`)
	am, err := app.LoadFromAppDir(appDir)
	if err != nil {
		t.Fatalf("load app: %v", err)
	}
	if err := (osdk.Generator{
		Snapshot: snap,
		AppName:  am.Metadata.Name,
		Binds:    osdk.BindsFromApp(am),
		OutDir:   filepath.Join(appDir, "osdk"),
	}).Generate(); err != nil {
		t.Fatalf("osdk: %v", err)
	}
	osdkBody, err := os.ReadFile(filepath.Join(appDir, "osdk", "osdk.go"))
	if err != nil {
		t.Fatalf("read osdk: %v", err)
	}
	if !strings.Contains(string(osdkBody), "type Customer struct") {
		t.Fatalf("osdk did not expose Customer; got:\n%s", osdkBody)
	}

	// 6. Generate infra for the app. No queue resource → no missing-layer error.
	if err := (app.Generator{Root: root, BSP: "local", Adapters: map[string]string{}}).Generate(am); err != nil {
		t.Fatalf("generator: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "infra/k8s/apps/portal/deployment.yaml")); err != nil {
		t.Fatalf("missing deployment.yaml: %v", err)
	}
}

func must(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
