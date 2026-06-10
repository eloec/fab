package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// scaffoldCLIFoundry writes a minimal foundry tree for CLI tests: manifest,
// one app with a queue + http port, one Go-service layer, one assembly, and a
// dev deployment manifest.
func scaffoldCLIFoundry(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"foundry.yaml": `apiVersion: fab/v1
kind: Foundry
metadata: { name: acme }
spec:
  bsp: aws
  layers:
    - { name: meta-elo, version: ">=1.0.0" }
    - { name: meta-events, version: ">=1.0.0" }
  adapters:
    queue: sqs
    compute: kubernetes
`,
		"apps/portal/app.yaml": `apiVersion: fab/v1
kind: App
metadata: { name: portal }
spec:
  ontology: { name: acme, tag: prod }
  binds:
    reads: [Customer]
  resources:
    order-events:
      type: queue
  compute:
    replicas: { min: 2, max: 5 }
    autoscale: { metric: cpu, target: 70 }
    ports:
      - { name: http, port: 8080 }
`,
		"layers/meta-elo/layer.yaml": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-elo, version: 1.0.0 }
spec: { type: schema }
`,
		"layers/meta-events/layer.yaml": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-events, version: 1.0.0 }
spec: { type: schema }
`,
		"layers/meta-marine/layer.yaml": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-marine, version: 1.0.0 }
spec:
  type: service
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
		"deployments/dev.yaml": `apiVersion: fab/v1
kind: Deployment
metadata: { name: dev }
spec:
  bsp: aws
  apps:
    - name: portal
      replicas: { min: 1, max: 1 }
  assemblies:
    - name: core-services
      replicas: { min: 1, max: 1 }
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
	t.Setenv("FAB_ROOT", root)
	return root
}

// runJSON executes cmd with args and globalJSON enabled, returning the parsed
// jsonout envelope.
func runJSON(t *testing.T, cmd *cobra.Command, args ...string) (map[string]any, error) {
	t.Helper()
	old := globalJSON
	globalJSON = true
	t.Cleanup(func() { globalJSON = old })

	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	err := cmd.Execute()
	out := map[string]any{}
	dec := json.NewDecoder(&buf)
	if decErr := dec.Decode(&out); decErr != nil {
		t.Fatalf("decode output (err=%v): %v\noutput: %s", err, decErr, buf.String())
	}
	return out, err
}

// TestDeployPlanMode — `fab deploy <app> --env <env>` without --apply emits
// a structured plan: generated files plus the terraform/kubectl commands.
func TestDeployPlanMode(t *testing.T) {
	root := scaffoldCLIFoundry(t)
	out, err := runJSON(t, newDeployCmd(), "portal", "--env", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if out["status"] != "ok" {
		t.Fatalf("status: %v", out)
	}
	data := out["data"].(map[string]any)
	if data["applied"] != false {
		t.Errorf("plan mode must not apply: %v", data["applied"])
	}
	files := toStrings(data["files"])
	for _, want := range []string{
		"infra/apps/portal/order-events.tf",
		"infra/apps/portal/iam.tf",
		"infra/k8s/apps/portal/deployment.yaml",
		"infra/k8s/apps/portal/hpa.yaml",
		"infra/k8s/apps/portal/secrets.yaml",
		"infra/k8s/apps/portal/ingress.yaml",
	} {
		if !contains(files, want) {
			t.Errorf("plan files missing %s: %v", want, files)
		}
	}
	commands := toStrings(data["commands"])
	for _, want := range []string{
		"terraform -chdir=infra/apps/portal init",
		"terraform -chdir=infra/apps/portal apply -auto-approve -var=environment=dev",
		"kubectl apply -f infra/k8s/apps/portal",
	} {
		if !contains(commands, want) {
			t.Errorf("plan commands missing %q: %v", want, commands)
		}
	}
	// Deploy pins the rendered artifacts for promote.
	if _, err := os.Stat(filepath.Join(root, ".fab/deploy/dev/portal/k8s/ingress.yaml")); err != nil {
		t.Errorf("pinned artifacts missing: %v", err)
	}
}

// TestDeployDeploymentManifest — `fab deploy --deployment deployments/dev.yaml`
// plans every referenced app and assembly.
func TestDeployDeploymentManifest(t *testing.T) {
	scaffoldCLIFoundry(t)
	out, err := runJSON(t, newDeployCmd(), "--deployment", "deployments/dev.yaml")
	if err != nil {
		t.Fatal(err)
	}
	data := out["data"].(map[string]any)
	files := toStrings(data["files"])
	if !contains(files, "infra/k8s/assemblies/core-services/routing.yaml") {
		t.Errorf("deployment plan missing routing ConfigMap: %v", files)
	}
	commands := toStrings(data["commands"])
	if !contains(commands, "kubectl apply -f infra/k8s/assemblies/core-services") {
		t.Errorf("deployment plan missing assembly kubectl command: %v", commands)
	}
}

// TestDeployDeploymentManifestRejectsGhostTargets — §10 validation surfaces
// as a structured error.
func TestDeployDeploymentManifestRejectsGhostTargets(t *testing.T) {
	root := scaffoldCLIFoundry(t)
	bad := `apiVersion: fab/v1
kind: Deployment
metadata: { name: bad }
spec:
  apps:
    - name: ghost-app
`
	if err := os.WriteFile(filepath.Join(root, "deployments/bad.yaml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runJSON(t, newDeployCmd(), "--deployment", "deployments/bad.yaml")
	if err == nil {
		t.Fatal("expected error for ghost target")
	}
	errs := out["errors"].([]any)
	if code := errs[0].(map[string]any)["code"]; code != "UNKNOWN_DEPLOYMENT_TARGET" {
		t.Errorf("code: %v", code)
	}
}

// TestPromoteUsesPinnedArtifacts — `fab deploy promote` re-renders the
// from-env's pinned artifacts for the target env.
func TestPromoteUsesPinnedArtifacts(t *testing.T) {
	root := scaffoldCLIFoundry(t)
	if _, err := runJSON(t, newDeployCmd(), "portal", "--env", "dev"); err != nil {
		t.Fatal(err)
	}
	out, err := runJSON(t, newDeployCmd(), "promote", "portal", "dev", "staging")
	if err != nil {
		t.Fatal(err)
	}
	data := out["data"].(map[string]any)
	if data["env"] != "staging" {
		t.Errorf("env: %v", data["env"])
	}
	commands := toStrings(data["commands"])
	if !contains(commands, "kubectl apply -f .fab/deploy/staging/portal/k8s") {
		t.Errorf("promote commands: %v", commands)
	}
	ing, err := os.ReadFile(filepath.Join(root, ".fab/deploy/staging/portal/k8s/ingress.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ing), "portal.staging.example.com") {
		t.Errorf("promoted ingress host not re-rendered:\n%s", ing)
	}
}

// TestPromoteWithoutPinnedArtifactsFails: promote needs a prior deploy.
func TestPromoteWithoutPinnedArtifactsFails(t *testing.T) {
	scaffoldCLIFoundry(t)
	out, err := runJSON(t, newDeployCmd(), "promote", "portal", "staging", "prod")
	if err == nil {
		t.Fatal("expected error without pinned artifacts")
	}
	errs := out["errors"].([]any)
	if code := errs[0].(map[string]any)["code"]; code != "NO_PINNED_ARTIFACTS" {
		t.Errorf("code: %v", code)
	}
}

func toStrings(v any) []string {
	items, _ := v.([]any)
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s, ok := it.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
