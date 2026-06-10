package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/foundry"
)

const adapterTestFoundry = `# acme foundry — comment must survive adapter set
apiVersion: fab/v1
kind: Foundry
metadata:
  name: acme
spec:
  bsp: local
  layers:
    - name: meta-elo
  adapters:
    secrets: local-vault # dev default
environments:
  dev:
    adapters:
      queue: memory
`

func setupAdapterFoundry(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "foundry.yaml"), []byte(adapterTestFoundry), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAB_ROOT", root)
	return root
}

func execAdapter(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	cmd := newAdapterCmd()
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

// TestAdapterSetRoundTrip rewrites adapters.<facade> on a temp foundry.yaml
// and verifies the typed manifest reads it back — with comments intact
// (yaml.Node surgery, not a struct round-trip).
func TestAdapterSetRoundTrip(t *testing.T) {
	root := setupAdapterFoundry(t)

	if _, err := execAdapter(t, "set", "queue", "memory"); err != nil {
		t.Fatal(err)
	}
	m, err := foundry.LoadManifest(filepath.Join(root, "foundry.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Spec.Adapters["queue"] != "memory" {
		t.Errorf("adapters.queue = %q", m.Spec.Adapters["queue"])
	}
	if m.Spec.Adapters["secrets"] != "local-vault" {
		t.Errorf("existing selection lost: %v", m.Spec.Adapters)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "foundry.yaml"))
	if !strings.Contains(string(raw), "# acme foundry") {
		t.Error("top-of-file comment destroyed by adapter set")
	}
	if !strings.Contains(string(raw), "# dev default") {
		t.Error("inline comment destroyed by adapter set")
	}

	// Updating an existing key in place.
	if _, err := execAdapter(t, "set", "secrets", "file"); err != nil {
		t.Fatal(err)
	}
	m, _ = foundry.LoadManifest(filepath.Join(root, "foundry.yaml"))
	if m.Spec.Adapters["secrets"] != "file" {
		t.Errorf("adapters.secrets = %q", m.Spec.Adapters["secrets"])
	}
}

func TestAdapterSetRejectsUnknownAdapter(t *testing.T) {
	setupAdapterFoundry(t)
	if _, err := execAdapter(t, "set", "queue", "definitely-not-registered"); err == nil {
		t.Fatal("unknown adapter should fail")
	}
	if _, err := execAdapter(t, "set", "not-a-facade", "x"); err == nil {
		t.Fatal("unknown facade should fail")
	}
	// JSON mode: envelope with code + fix instead of a bare error.
	globalJSON = true
	defer func() { globalJSON = false }()
	out, err := execAdapter(t, "set", "queue", "definitely-not-registered")
	if err != nil {
		t.Fatalf("json mode returns the envelope, not an error: %v", err)
	}
	var resp struct {
		Status string `json:"status"`
		Errors []struct {
			Code string         `json:"code"`
			Fix  map[string]any `json:"fix"`
		} `json:"errors"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("parse envelope: %v\n%s", err, out)
	}
	if resp.Status != "error" || len(resp.Errors) != 1 || resp.Errors[0].Code != "UNKNOWN_ADAPTER" {
		t.Errorf("envelope: %s", out)
	}
	if resp.Errors[0].Fix == nil {
		t.Error("structured error must carry a fix (design rule 3)")
	}
}

func TestAdapterListShowsEnvOverrides(t *testing.T) {
	setupAdapterFoundry(t)
	globalJSON = true
	defer func() { globalJSON = false }()
	out, err := execAdapter(t, "list")
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Data []adapterListEntry `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	byFacade := map[string]adapterListEntry{}
	for _, e := range resp.Data {
		byFacade[e.Facade] = e
	}
	if byFacade["secrets"].Active != "local-vault" {
		t.Errorf("secrets: %+v", byFacade["secrets"])
	}
	if byFacade["queue"].Environments["dev"] != "memory" {
		t.Errorf("queue env override missing: %+v", byFacade["queue"])
	}
}

func TestAdapterAvailableGroupsByFacade(t *testing.T) {
	globalJSON = true
	defer func() { globalJSON = false }()
	out, err := execAdapter(t, "available")
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Data map[string][]struct {
			Name      string `json:"name"`
			Installed bool   `json:"installed"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	queue := resp.Data["queue"]
	if len(queue) == 0 {
		t.Fatal("queue facade missing from available")
	}
	seen := map[string]bool{}
	for _, q := range queue {
		seen[q.Name] = q.Installed
	}
	if !seen["memory"] || !seen["mock"] {
		t.Errorf("installed queue adapters: %v", seen)
	}
	if installed, ok := seen["sqs"]; !ok || installed {
		t.Errorf("sqs should be listed as not installed: %v", seen)
	}
}
