package app_test

import (
	"os"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/app"
)

// TestAddResourceRoundTrip — `fab app add-resource` (elo_apps.md §8): the
// edit lands in app.yaml, the file still parses, and existing field order is
// preserved.
func TestAddResourceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := writeAppYAML(t, dir, `apiVersion: fab/v1
kind: App
metadata:
  name: customer-portal
spec:
  ontology:
    name: acme
    tag: prod
  binds:
    reads: [Customer]
  resources:
    uploads:
      type: storage
  compute:
    replicas: { min: 1, max: 2 }
`)
	if err := app.AddResource(p, "order-events", "queue"); err != nil {
		t.Fatal(err)
	}
	m, err := app.LoadManifest(p)
	if err != nil {
		t.Fatalf("round-trip parse: %v", err)
	}
	r, ok := m.Spec.Resources["order-events"]
	if !ok || r.Type != "queue" {
		t.Fatalf("resource not added: %+v", m.Spec.Resources)
	}
	if m.Spec.Resources["uploads"].Type != "storage" {
		t.Errorf("existing resource lost: %+v", m.Spec.Resources)
	}

	body, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	out := string(body)
	// Field order preserved: ontology before binds before resources before compute.
	for _, pair := range [][2]string{{"ontology:", "binds:"}, {"binds:", "resources:"}, {"resources:", "compute:"}, {"uploads:", "order-events:"}} {
		if strings.Index(out, pair[0]) >= strings.Index(out, pair[1]) {
			t.Errorf("field order broken: %q should come before %q:\n%s", pair[0], pair[1], out)
		}
	}
}

// TestAddResourceCreatesResourcesBlock: a manifest without spec.resources
// gains one.
func TestAddResourceCreatesResourcesBlock(t *testing.T) {
	dir := t.TempDir()
	p := writeAppYAML(t, dir, `apiVersion: fab/v1
kind: App
metadata: { name: x }
spec:
  binds:
    reads: [Customer]
`)
	if err := app.AddResource(p, "session-store", "cache"); err != nil {
		t.Fatal(err)
	}
	m, err := app.LoadManifest(p)
	if err != nil {
		t.Fatal(err)
	}
	if m.Spec.Resources["session-store"].Type != "cache" {
		t.Errorf("resources: %+v", m.Spec.Resources)
	}
}

func TestAddResourceRejectsDuplicatesAndUnknownTypes(t *testing.T) {
	dir := t.TempDir()
	p := writeAppYAML(t, dir, `apiVersion: fab/v1
kind: App
metadata: { name: x }
spec:
  resources:
    uploads: { type: storage }
`)
	if err := app.AddResource(p, "uploads", "queue"); err == nil || !strings.Contains(err.Error(), "already declared") {
		t.Errorf("duplicate: %v", err)
	}
	if err := app.AddResource(p, "fresh", "ufo"); err == nil || !strings.Contains(err.Error(), "unknown resource type") {
		t.Errorf("unknown type: %v", err)
	}
}
