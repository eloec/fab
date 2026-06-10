package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// withJSON forces the global --json flag for one test.
func withJSON(t *testing.T) {
	t.Helper()
	prev := globalJSON
	globalJSON = true
	t.Cleanup(func() { globalJSON = prev })
}

// execPipeline runs `fab pipeline <args...>` and returns stdout.
func execPipeline(t *testing.T, args ...string) string {
	t.Helper()
	cmd := newPipelineCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("fab pipeline %v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

func decodeEnvelope(t *testing.T, raw string) map[string]any {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, raw)
	}
	return env
}

// tempFoundry builds a throwaway foundry with one file-source pipeline and
// one kafka-source pipeline.
func tempFoundry(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite := func(rel, body string) {
		t.Helper()
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("pipelines/sync_customers.yaml", `apiVersion: fab/v1
kind: Pipeline
metadata:
  name: sync_customers
  layer: app
spec:
  trigger:
    on_demand: true
  source:
    adapter: file
    connection: data/customers.csv
  target:
    objectType: Customer
    mapping:
      id: source.id
      email: source.email
      tier: source.tier
  mode: upsert
`)
	mustWrite("data/customers.csv", "id,email,tier\nc1,a@x.com,free\nc2,b@x.com,pro\n")
	mustWrite("pipelines/ingest_payments.yaml", `apiVersion: fab/v1
kind: Pipeline
metadata:
  name: ingest_payments
  layer: app
spec:
  trigger:
    streaming:
      source: stripe_events
      consumer_group: elo-payments
      delivery: exactly_once
  source:
    adapter: kafka
  target:
    objectType: Payment
    mapping:
      id: source.id
      amount: source.amount
  mode: upsert
`)
	return dir
}

func TestPipelineRunJSON(t *testing.T) {
	withJSON(t)
	dir := tempFoundry(t)
	env := decodeEnvelope(t, execPipeline(t, "run", "sync_customers", "--root", dir))
	if env["status"] != "ok" {
		t.Fatalf("envelope: %v", env)
	}
	data := env["data"].(map[string]any)
	if data["run_id"] == "" || data["trigger"] != "on_demand" {
		t.Errorf("run record: %v", data)
	}
	result := data["result"].(map[string]any)
	if result["fetched"] != float64(2) || result["upserted"] != float64(2) || result["errors"] != float64(0) {
		t.Errorf("result: %v", result)
	}
	// The run is persisted for status/show.
	if _, err := os.Stat(filepath.Join(dir, ".fab", "pipeline-runs.json")); err != nil {
		t.Errorf("run store missing: %v", err)
	}
}

func TestPipelineRunAdapterNotInstalledJSON(t *testing.T) {
	withJSON(t)
	dir := tempFoundry(t)
	env := decodeEnvelope(t, execPipeline(t, "run", "ingest_payments", "--root", dir))
	if env["status"] != "error" {
		t.Fatalf("envelope: %v", env)
	}
	errs := env["errors"].([]any)
	first := errs[0].(map[string]any)
	if first["code"] != "ADAPTER_NOT_INSTALLED" {
		t.Errorf("code: %v", first["code"])
	}
	if first["fix"] == nil {
		t.Error("structured error must carry a fix")
	}
	msg := first["message"].(string)
	for _, sub := range []string{"kafka", "not installed"} {
		if !bytes.Contains([]byte(msg), []byte(sub)) {
			t.Errorf("message %q missing %q", msg, sub)
		}
	}
}

func TestPipelineUnknownNameJSON(t *testing.T) {
	withJSON(t)
	dir := tempFoundry(t)
	env := decodeEnvelope(t, execPipeline(t, "run", "nope", "--root", dir))
	if env["status"] != "error" {
		t.Fatalf("envelope: %v", env)
	}
	first := env["errors"].([]any)[0].(map[string]any)
	if first["code"] != "PIPELINE_NOT_FOUND" || first["fix"] == nil {
		t.Errorf("error: %v", first)
	}
}

func TestPipelineStatusAndShowJSON(t *testing.T) {
	withJSON(t)
	dir := tempFoundry(t)
	runEnv := decodeEnvelope(t, execPipeline(t, "run", "sync_customers", "--root", dir))
	runID := runEnv["data"].(map[string]any)["run_id"].(string)

	statusEnv := decodeEnvelope(t, execPipeline(t, "status", "--root", dir))
	if statusEnv["status"] != "ok" {
		t.Fatalf("envelope: %v", statusEnv)
	}
	entries := statusEnv["data"].([]any)
	if len(entries) != 2 {
		t.Fatalf("entries: %v", entries)
	}
	byName := map[string]map[string]any{}
	for _, e := range entries {
		m := e.(map[string]any)
		byName[m["pipeline"].(string)] = m
	}
	if byName["ingest_payments"]["streaming"] != true || byName["ingest_payments"]["last_run"] != nil {
		t.Errorf("ingest_payments entry: %v", byName["ingest_payments"])
	}
	sc := byName["sync_customers"]
	if sc["streaming"] != false || sc["last_run"] == nil {
		t.Errorf("sync_customers entry: %v", sc)
	}

	showEnv := decodeEnvelope(t, execPipeline(t, "show", "sync_customers", "--run-id", runID[:8], "--root", dir))
	if showEnv["status"] != "ok" {
		t.Fatalf("envelope: %v", showEnv)
	}
	shown := showEnv["data"].(map[string]any)
	if shown["run_id"] != runID {
		t.Errorf("show resolved %v, want %v", shown["run_id"], runID)
	}
}

func TestPipelineReplayJSON(t *testing.T) {
	withJSON(t)
	dir := tempFoundry(t)
	buffer := filepath.Join(dir, ".fab", "streams", "ingest_payments.jsonl")
	if err := os.MkdirAll(filepath.Dir(buffer), 0o755); err != nil {
		t.Fatal(err)
	}
	lines := `{"offset":"2026-03-14T00:00:00Z","data":{"id":"p1","amount":100}}
{"offset":"2026-03-15T00:00:00Z","data":{"id":"p2","amount":200}}
{"offset":"2026-03-15T06:00:00Z","data":{"id":"p3","amount":300}}
`
	if err := os.WriteFile(buffer, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	env := decodeEnvelope(t, execPipeline(t, "replay", "ingest_payments", "--from", "2026-03-15T00:00:00Z", "--root", dir))
	if env["status"] != "ok" {
		t.Fatalf("envelope: %v", env)
	}
	data := env["data"].(map[string]any)
	if data["trigger"] != "replay" {
		t.Errorf("trigger: %v", data["trigger"])
	}
	result := data["result"].(map[string]any)
	if result["fetched"] != float64(2) || result["upserted"] != float64(2) {
		t.Errorf("replay should cover events at/after --from: %v", result)
	}
	// Checkpoint advanced to the last replayed offset.
	var cps map[string]map[string]string
	b, err := os.ReadFile(filepath.Join(dir, ".fab", "checkpoints.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &cps); err != nil {
		t.Fatal(err)
	}
	if cps["ingest_payments"]["elo-payments"] != "2026-03-15T06:00:00Z" {
		t.Errorf("checkpoint: %v", cps)
	}
}

func TestPipelineReplayRejectsBatchPipeline(t *testing.T) {
	withJSON(t)
	dir := tempFoundry(t)
	env := decodeEnvelope(t, execPipeline(t, "replay", "sync_customers", "--from", "2026-03-15T00:00:00Z", "--root", dir))
	if env["status"] != "error" {
		t.Fatalf("envelope: %v", env)
	}
	first := env["errors"].([]any)[0].(map[string]any)
	if first["code"] != "NOT_STREAMING" {
		t.Errorf("error: %v", first)
	}
}
