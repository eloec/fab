package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Repro for the review claim: deployment manifest replica overrides are
// parsed but silently ignored.
func TestReproReplicaOverrideIgnored(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"foundry.yaml": `apiVersion: fab/v1
kind: Foundry
metadata: { name: acme }
spec:
  bsp: aws
  layers:
    - { name: meta-elo, version: ">=1.0.0" }
  adapters:
    queue: sqs
    compute: kubernetes
`,
		"apps/customer-portal/app.yaml": `apiVersion: fab/v1
kind: App
metadata: { name: customer-portal }
spec:
  ontology: { name: acme, tag: prod }
  binds:
    reads: [Customer]
  compute:
    replicas: { min: 2, max: 10 }
    autoscale: { metric: cpu, target: 70 }
    ports:
      - { name: http, port: 8080 }
`,
		"layers/meta-elo/layer.yaml": `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-elo, version: 1.0.0 }
spec: { type: schema }
`,
		"deployments/prod.yaml": `apiVersion: fab/v1
kind: Deployment
metadata: { name: prod }
spec:
  bsp: aws
  apps:
    - name: customer-portal
      replicas: { min: 3, max: 20 }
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

	out, err := runJSON(t, newDeployCmd(), "--deployment", "deployments/prod.yaml")
	if err != nil {
		t.Fatalf("deploy failed: %v\n%v", err, out)
	}
	t.Logf("status: %v", out["status"])
	data, _ := out["data"].(map[string]any)
	if w, ok := data["warnings"]; ok {
		t.Logf("warnings: %v", w)
	} else {
		t.Logf("warnings: (none)")
	}

	dep, err := os.ReadFile(filepath.Join(root, "infra/k8s/apps/customer-portal/deployment.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	hpa, err := os.ReadFile(filepath.Join(root, "infra/k8s/apps/customer-portal/hpa.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("deployment.yaml replicas line: %q", lineContaining(string(dep), "replicas:"))
	t.Logf("hpa.yaml minReplicas line: %q", lineContaining(string(hpa), "minReplicas:"))
	t.Logf("hpa.yaml maxReplicas line: %q", lineContaining(string(hpa), "maxReplicas:"))

	if strings.Contains(string(dep), "replicas: 3") || strings.Contains(string(hpa), "maxReplicas: 20") {
		t.Log("OVERRIDE APPLIED — claim refuted")
	} else {
		t.Log("OVERRIDE IGNORED — claim confirmed")
	}
}

func lineContaining(s, sub string) string {
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, sub) {
			return strings.TrimSpace(l)
		}
	}
	return "(not found)"
}
