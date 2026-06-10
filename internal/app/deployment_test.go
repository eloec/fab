package app_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/app"
)

const prodDeployment = `apiVersion: fab/v1
kind: Deployment
metadata:
  name: prod
spec:
  bsp: aws
  region: us-east-1
  ontology:
    name: acme-corp
    tag: prod
  apps:
    - name: customer-portal
      replicas: { min: 3, max: 20 }
    - name: admin-api
      replicas: { min: 2, max: 5 }
  assemblies:
    - name: core-services
      replicas: { min: 3, max: 20 }
  excludes:
    - layer: meta-auth
      adapter: okta
`

// TestLoadDeploymentParsesTheImageRecipe covers elo_apps.md §10.
func TestLoadDeploymentParsesTheImageRecipe(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "prod.yaml")
	if err := os.WriteFile(p, []byte(prodDeployment), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := app.LoadDeployment(p)
	if err != nil {
		t.Fatal(err)
	}
	if d.Metadata.Name != "prod" || d.Spec.BSP != "aws" || d.Spec.Region != "us-east-1" {
		t.Errorf("header: %+v", d)
	}
	if d.Spec.Ontology == nil || d.Spec.Ontology.Tag != "prod" {
		t.Errorf("ontology: %+v", d.Spec.Ontology)
	}
	if len(d.Spec.Apps) != 2 || d.Spec.Apps[0].Name != "customer-portal" || d.Spec.Apps[0].Replicas.Max != 20 {
		t.Errorf("apps: %+v", d.Spec.Apps)
	}
	if len(d.Spec.Assemblies) != 1 || d.Spec.Assemblies[0].Name != "core-services" {
		t.Errorf("assemblies: %+v", d.Spec.Assemblies)
	}
	if len(d.Spec.Excludes) != 1 || d.Spec.Excludes[0].Adapter != "okta" {
		t.Errorf("excludes: %+v", d.Spec.Excludes)
	}
}

func TestLoadDeploymentRejectsBadKind(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(p, []byte("apiVersion: fab/v1\nkind: App\nmetadata: { name: x }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := app.LoadDeployment(p); err == nil || !strings.Contains(err.Error(), "kind must be Deployment") {
		t.Fatalf("expected kind error, got %v", err)
	}
}

// TestCheckTargetsFlagsMissingAppsAndAssemblies — §10 validation: referenced
// targets must exist in the repo.
func TestCheckTargetsFlagsMissingAppsAndAssemblies(t *testing.T) {
	d := &app.Deployment{
		APIVersion: "fab/v1", Kind: "Deployment",
		Metadata: app.DeploymentMeta{Name: "prod"},
		Spec: app.DeploymentSpec{
			Apps:       []app.DeploymentTarget{{Name: "customer-portal"}, {Name: "ghost-app"}},
			Assemblies: []app.DeploymentTarget{{Name: "core-services"}, {Name: "ghost-assembly"}},
		},
	}
	errs := d.CheckTargets(
		map[string]bool{"customer-portal": true},
		map[string]bool{"core-services": true},
	)
	if len(errs) != 2 {
		t.Fatalf("want 2 errors, got %v", errs)
	}
	if !strings.Contains(errs[0].Error(), "ghost-app") || !strings.Contains(errs[1].Error(), "ghost-assembly") {
		t.Errorf("errors: %v", errs)
	}
}

func TestLoadDeploymentsDiscoversAll(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "deployments")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dev", "prod"} {
		body := strings.Replace(prodDeployment, "name: prod", "name: "+name, 1)
		if err := os.WriteFile(filepath.Join(dir, name+".yaml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := app.LoadDeployments(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 2 || ds[0].Metadata.Name != "dev" || ds[1].Metadata.Name != "prod" {
		t.Errorf("deployments: %v", ds)
	}
}
