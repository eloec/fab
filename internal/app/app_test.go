package app_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/app"
)

func writeAppYAML(t *testing.T, dir, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, app.ManifestFile)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadManifestParsesResourcesAndBinds(t *testing.T) {
	dir := t.TempDir()
	p := writeAppYAML(t, dir, `apiVersion: fab/v1
kind: App
metadata: { name: customer-portal }
spec:
  language: go
  ontology: { name: acme, tag: prod }
  binds:
    reads: [Customer, Order]
    actions: [PlaceOrder]
  resources:
    order-events:
      type: queue
      config: { visibility_timeout: 60 }
    uploads:
      type: storage
  compute:
    replicas: { min: 2, max: 5 }
    ports: [{ name: grpc, port: 50051 }]
`)
	m, err := app.LoadManifest(p)
	if err != nil {
		t.Fatal(err)
	}
	if m.Metadata.Name != "customer-portal" {
		t.Errorf("name: %s", m.Metadata.Name)
	}
	if len(m.Spec.Binds.Reads) != 2 {
		t.Errorf("binds.reads len=%d", len(m.Spec.Binds.Reads))
	}
	if len(m.Spec.Resources) != 2 {
		t.Errorf("resources len=%d", len(m.Spec.Resources))
	}
}

func TestValidateRejectsUnknownResourceType(t *testing.T) {
	dir := t.TempDir()
	p := writeAppYAML(t, dir, `apiVersion: fab/v1
kind: App
metadata: { name: x }
spec:
  resources:
    bad: { type: ufo }
`)
	if _, err := app.LoadManifest(p); err == nil {
		t.Fatal("expected error for unknown resource type")
	}
}

func TestCheckLayerDependenciesFlagsMissingLayer(t *testing.T) {
	m := &app.Manifest{
		APIVersion: "fab/v1", Kind: "App",
		Metadata: app.ManifestMeta{Name: "x"},
		Spec: app.ManifestSpec{
			Resources: map[string]app.Resource{"q": {Type: "queue"}},
		},
	}
	errs := m.CheckLayerDependencies(map[string]bool{"meta-elo": true})
	if len(errs) == 0 {
		t.Fatal("expected error: meta-events not active")
	}
}

func TestGenerateProducesTerraformAndKubernetes(t *testing.T) {
	root := t.TempDir()
	m := &app.Manifest{
		APIVersion: "fab/v1", Kind: "App",
		Metadata: app.ManifestMeta{Name: "portal"},
		Spec: app.ManifestSpec{
			Resources: map[string]app.Resource{"q": {Type: "queue", Config: map[string]any{"visibility_timeout": 45}}},
			Compute: &app.ComputeSpec{
				Replicas: &app.Replicas{Min: 2, Max: 3},
				Ports:    []app.PortSpec{{Name: "grpc", Port: 50051}},
			},
		},
	}
	g := app.Generator{Root: root, BSP: "aws", Adapters: map[string]string{"queue": "sqs"}}
	if err := g.Generate(m); err != nil {
		t.Fatal(err)
	}
	tf, err := os.ReadFile(filepath.Join(root, "infra/apps/portal/q.tf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(tf), "aws_sqs_queue") {
		t.Errorf("expected aws_sqs_queue in q.tf, got:\n%s", tf)
	}
	if !strings.Contains(string(tf), "GENERATED") {
		t.Errorf("expected GENERATED header in q.tf")
	}
	if _, err := os.Stat(filepath.Join(root, "infra/k8s/apps/portal/deployment.yaml")); err != nil {
		t.Errorf("missing deployment.yaml: %v", err)
	}
}
