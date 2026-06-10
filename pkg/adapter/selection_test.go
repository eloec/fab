package adapter_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/pkg/adapter"
)

const selectionYAML = `
apiVersion: fab/v1
kind: Foundry
metadata: { name: acme }
spec:
  layers:
    - { name: meta-elo }
adapters:
  queue: sqs
  queue_config:
    region: us-east-1
    account_id: "123456789012"
    queue_prefix: acme-prod-
  ai: anthropic
  ai_config:
    api_key: ssm://prod/anthropic/api-key
    default_model: claude-sonnet-4-6
environments:
  dev:
    adapters:
      queue: localstack-sqs
      queue_config:
        endpoint_url: http://localhost:4566
        region: us-east-1
      ai_config:
        default_model: claude-haiku-4-5
`

// TestSelectionEnvOverridesMerge is the env-merge contract from
// elo_adapters.md §7: switching adapters replaces the config; keeping the
// adapter merges env keys over base keys.
func TestSelectionEnvOverridesMerge(t *testing.T) {
	f, err := adapter.ParseAdaptersFile([]byte(selectionYAML))
	if err != nil {
		t.Fatal(err)
	}

	base := f.Selection("")
	if base[adapter.FacadeQueue].Name != "sqs" {
		t.Errorf("base queue = %q", base[adapter.FacadeQueue].Name)
	}
	if base[adapter.FacadeQueue].Config.Get("queue_prefix", "") != "acme-prod-" {
		t.Errorf("base queue config: %v", base[adapter.FacadeQueue].Config)
	}

	dev := f.Selection("dev")
	q := dev[adapter.FacadeQueue]
	if q.Name != "localstack-sqs" {
		t.Errorf("dev queue = %q", q.Name)
	}
	if q.Config.Get("endpoint_url", "") != "http://localhost:4566" {
		t.Errorf("dev queue config missing endpoint_url: %v", q.Config)
	}
	// The adapter changed → base sqs config must not leak into localstack.
	if _, leaked := q.Config["queue_prefix"]; leaked {
		t.Errorf("base config leaked into different dev adapter: %v", q.Config)
	}

	// ai keeps the same adapter → configs merge, env key wins.
	ai := dev[adapter.FacadeAI]
	if ai.Name != "anthropic" {
		t.Errorf("dev ai = %q", ai.Name)
	}
	if ai.Config.Get("default_model", "") != "claude-haiku-4-5" {
		t.Errorf("env should win per key: %v", ai.Config)
	}
	if ai.Config.Get("api_key", "") != "ssm://prod/anthropic/api-key" {
		t.Errorf("base key should survive the merge: %v", ai.Config)
	}
}

func TestLoadSelectionFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "foundry.yaml")
	if err := os.WriteFile(path, []byte(selectionYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	sel, err := adapter.LoadSelectionFile(path, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if sel[adapter.FacadeQueue].Name != "localstack-sqs" {
		t.Errorf("queue = %q", sel[adapter.FacadeQueue].Name)
	}
}

// TestSelectionSpecLevelAdapters covers the internal/foundry layout where
// adapters live under spec rather than at the top level.
func TestSelectionSpecLevelAdapters(t *testing.T) {
	raw := []byte("spec:\n  adapters:\n    secrets: local-vault\n")
	f, err := adapter.ParseAdaptersFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	sel := f.Selection("")
	if sel[adapter.FacadeSecrets].Name != "local-vault" {
		t.Errorf("secrets = %q", sel[adapter.FacadeSecrets].Name)
	}
}

func TestLoadSelectionFromTypedManifest(t *testing.T) {
	m := &foundry.Manifest{Spec: foundry.ManifestSpec{Adapters: map[string]string{
		"queue": "memory",
		"ai":    "local",
	}}}
	sel := adapter.LoadSelection(m, "dev")
	if sel[adapter.FacadeQueue].Name != "memory" || sel[adapter.FacadeAI].Name != "local" {
		t.Errorf("got %v", sel)
	}
	if len(adapter.LoadSelection(nil, "")) != 0 {
		t.Error("nil manifest should return empty selection")
	}
}
