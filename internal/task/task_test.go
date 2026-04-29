package task_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/task"
)

func TestMergeWritesModDirectivesForLayersWithJustfiles(t *testing.T) {
	root := t.TempDir()

	// Two layers: one with a justfile (meta-marine), one without (meta-elo).
	must := func(p, body string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must(filepath.Join(root, "layers/meta-elo/layer.yaml"), `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-elo, version: 1.0.0 }
spec: {}
`)
	must(filepath.Join(root, "layers/meta-marine/layer.yaml"), `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-marine, version: 1.0.0 }
spec:
  dependsOn: [{ name: meta-elo }]
  provides:
    tasks:
      justfile: justfile
      namespace: marine
`)
	must(filepath.Join(root, "layers/meta-marine/justfile"), `# layer task recipe
sync-vessels:
    @echo "syncing"
`)
	plan, err := layer.Resolver{Root: root}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Merge(task.MergeOptions{Root: root, Plan: plan}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(root, task.GeneratedJustfile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "mod marine '../layers/meta-marine'") {
		t.Errorf("missing mod directive; got:\n%s", body)
	}
	if strings.Contains(string(body), "meta-elo") {
		t.Errorf("meta-elo should be skipped; got:\n%s", body)
	}
}

func TestMergeFailsWhenDeclaredJustfileIsMissing(t *testing.T) {
	root := t.TempDir()
	must := func(p, body string) {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	must(filepath.Join(root, "layers/meta-bad/layer.yaml"), `apiVersion: fab/v1
kind: Layer
metadata: { name: meta-bad, version: 1.0.0 }
spec:
  provides:
    tasks: { justfile: justfile, namespace: bad }
`)
	plan, err := layer.Resolver{Root: root}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Merge(task.MergeOptions{Root: root, Plan: plan}); err == nil {
		t.Fatal("expected error: declared justfile is missing")
	}
}
