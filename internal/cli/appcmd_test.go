package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAppAddResourceRoundTrip — `fab app add-resource <app> <type> <name>`
// edits app.yaml and the result still parses + builds.
func TestAppAddResourceRoundTrip(t *testing.T) {
	root := scaffoldCLIFoundry(t)
	out, err := runJSON(t, newAppCmd(), "add-resource", "portal", "queue", "billing-events")
	if err != nil {
		t.Fatal(err)
	}
	if out["status"] != "ok" {
		t.Fatalf("status: %v", out)
	}
	body, err := os.ReadFile(filepath.Join(root, "apps/portal/app.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "billing-events:") || !strings.Contains(string(body), "type: queue") {
		t.Errorf("app.yaml missing new resource:\n%s", body)
	}
	// Existing resource and field order survive the edit.
	if !strings.Contains(string(body), "order-events:") {
		t.Errorf("existing resource lost:\n%s", body)
	}
	if strings.Index(string(body), "ontology:") > strings.Index(string(body), "resources:") {
		t.Errorf("field order broken:\n%s", body)
	}
}

// TestAppAddResourceLayerGate — the §6 required-layer gate blocks resource
// types whose backing layer is not active.
func TestAppAddResourceLayerGate(t *testing.T) {
	scaffoldCLIFoundry(t) // meta-data (cache's backing layer) is not active
	out, err := runJSON(t, newAppCmd(), "add-resource", "portal", "cache", "session-store")
	if err == nil {
		t.Fatal("expected gate error for cache without meta-data")
	}
	errs := out["errors"].([]any)
	e := errs[0].(map[string]any)
	if e["code"] != "MISSING_LAYER_DEPENDENCY" {
		t.Errorf("code: %v", e["code"])
	}
	fix := e["fix"].(map[string]any)
	if fix["command"] != "fab layer add meta-data" {
		t.Errorf("fix command: %v", fix["command"])
	}
}

// TestAppShow — `fab app show` reports binding, resources with active
// adapters, and compute (elo_apps.md §8).
func TestAppShow(t *testing.T) {
	scaffoldCLIFoundry(t)
	out, err := runJSON(t, newAppCmd(), "show", "portal")
	if err != nil {
		t.Fatal(err)
	}
	data := out["data"].(map[string]any)
	if data["name"] != "portal" {
		t.Errorf("name: %v", data["name"])
	}
	ontology := data["ontology"].(map[string]any)
	if ontology["name"] != "acme" || ontology["tag"] != "prod" {
		t.Errorf("ontology: %v", ontology)
	}
	resources := data["resources"].([]any)
	if len(resources) != 1 {
		t.Fatalf("resources: %v", resources)
	}
	r := resources[0].(map[string]any)
	if r["name"] != "order-events" || r["type"] != "queue" || r["adapter"] != "sqs" {
		t.Errorf("resource line: %v", r)
	}
	binds := data["binds"].(map[string]any)
	if reads := binds["reads"].([]any); len(reads) != 1 || reads[0] != "Customer" {
		t.Errorf("binds: %v", binds)
	}
}

// TestBuildAssemblyMissingLayerJSON — `fab build <assembly> --json` maps the
// structured build error onto the jsonout envelope (elo_agentic.md §3).
func TestBuildAssemblyMissingLayerJSON(t *testing.T) {
	root := scaffoldCLIFoundry(t)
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
	out, err := runJSON(t, newBuildCmd(), "bad")
	if err == nil {
		t.Fatal("expected build error")
	}
	errs := out["errors"].([]any)
	e := errs[0].(map[string]any)
	if e["code"] != "MISSING_LAYER_DEPENDENCY" {
		t.Errorf("code: %v", e["code"])
	}
	fix := e["fix"].(map[string]any)
	if fix["command"] != "fab layer add meta-billing" {
		t.Errorf("fix: %v", fix)
	}
}

// TestBuildAssemblyViaCLI — the happy path generates the entrypoint set.
func TestBuildAssemblyViaCLI(t *testing.T) {
	root := scaffoldCLIFoundry(t)
	out, err := runJSON(t, newBuildCmd(), "core-services")
	if err != nil {
		t.Fatal(err)
	}
	if out["status"] != "ok" {
		t.Fatalf("status: %v", out)
	}
	for _, rel := range []string{
		"gen/assemblies/core_services/main.go",
		"gen/assemblies/core_services/Dockerfile",
		"infra/k8s/assemblies/core-services/routing.yaml",
	} {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Errorf("missing %s: %v", rel, err)
		}
	}
}
