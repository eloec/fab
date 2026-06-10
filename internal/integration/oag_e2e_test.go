package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/bundle"
	"github.com/fab-oss/foundry/internal/cli"
	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/pkg/elo/store"
)

// TestOAGEndToEnd drives the elo_oag.md workflow through the real CLI:
// scaffold → schema (vector property + embedding Function + Retriever) →
// validate → publish → seed → embed → doctor → retriever test → MCP.
func TestOAGEndToEnd(t *testing.T) {
	root := filepath.Join(t.TempDir(), "acme")
	if err := foundry.Scaffold(root, "acme"); err != nil {
		t.Fatalf("scaffold: %v", err)
	}
	cloner := bundle.MockCloner{Layers: []string{"meta-elo", "meta-core"}}
	if _, err := (foundry.Syncer{Root: root, Cloner: cloner, URL: "https://example.invalid/foundry.git"}).Run(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}

	// A local layer carrying the OAG schema: Customer with a vector property
	// (shape only), the embedding Function (computation), and a Retriever.
	must(t, filepath.Join(root, "layers/app/layer.yaml"), `apiVersion: fab/v1
kind: Layer
metadata: { name: app, version: 1.0.0, origin: local }
spec:
  dependsOn:
    - { name: meta-elo, version: ">=0.0.0" }
`)
	must(t, filepath.Join(root, "layers/app/schema/objects/customer.yaml"), `apiVersion: fab/v1
kind: ObjectType
metadata: { name: Customer, layer: app }
spec:
  primaryKey: id
  properties:
    - { name: id, type: string }
    - { name: name, type: string, indexed: true }
    - { name: description, type: string, indexed: true }
    - { name: tier, type: string, nullable: true }
    - name: name_embedding
      type: vector
      dimensions: 64
      index: { kind: hnsw, m: 16, ef_construction: 200, metric: cosine }
`)
	must(t, filepath.Join(root, "layers/app/schema/functions/embed_customer.yaml"), `apiVersion: fab/v1
kind: Function
metadata: { name: embed_customer, layer: app }
spec:
  trigger:
    on_object_updated:
      - object_type: Customer
        properties: [name, description]
  implementation:
    adapter: embedding
    model: fab-local-embed
    chunking: none
  input:
    reads:
      - object_type: Customer
        properties: [name, description]
  output:
    writes:
      - object_type: Customer
        property: name_embedding
        editPolicy: function_wins
`)
	must(t, filepath.Join(root, "layers/app/schema/retrievers/find_accounts.yaml"), `apiVersion: fab/v1
kind: Retriever
metadata: { name: find_accounts, layer: app }
spec:
  description: "Find customer accounts relevant to a natural-language description."
  objects:
    - object_type: Customer
      properties: [id, name, tier]
  operations: [filter, aggregate, inspect, traverse]
  query_preprocessing: none
  retrieve:
    semantic: { property: name_embedding, k: 5 }
    lexical: { property: description, k: 5 }
    fusion: rrf
  returns:
    properties: [id, name, tier]
`)

	// Activate the local layer.
	must(t, filepath.Join(root, "foundry.yaml"), `apiVersion: fab/v1
kind: Foundry
metadata: { name: acme }
spec:
  bsp: local
  layers:
    - { name: meta-elo, version: ">=0.0.0" }
    - { name: meta-core, version: ">=0.0.0" }
    - { name: app, version: ">=0.0.0" }
  adapters:
    embedding: local
    vector-index: memory
`)

	// Run everything from inside the foundry (the CLI walks up to find it).
	cwd, _ := os.Getwd()
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })

	run := func(args ...string) map[string]any {
		t.Helper()
		cmd := cli.NewRoot()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append(args, "--json", "--quiet"))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("fab %s: %v\n%s", strings.Join(args, " "), err, out.String())
		}
		var env map[string]any
		if err := json.Unmarshal(out.Bytes(), &env); err != nil {
			t.Fatalf("fab %s: non-JSON output: %v\n%s", strings.Join(args, " "), err, out.String())
		}
		if env["status"] != "ok" {
			t.Fatalf("fab %s: status=%v\n%s", strings.Join(args, " "), env["status"], out.String())
		}
		return env
	}

	// 1. The schema validates: vector shape, function ownership, retriever
	// references all hold.
	run("schema", "validate")

	// 2. Publish pins the snapshot and compiles the query module (A7).
	env := run("schema", "publish", "--version", "1.0.0")
	if data := env["data"].(map[string]any); data["compiled_queries"].(float64) < 3 {
		t.Fatalf("publish compiled too few queries: %v", data)
	}
	run("schema", "tag", "prod", "1.0.0")

	// 3. Seed the dev store the way a pipeline would (base-table writes).
	snap, err := layer.Composer{Root: root}.Compose("acme", "0.0.0-dev")
	if err != nil {
		t.Fatal(err)
	}
	st := store.NewMemStore(snap)
	rows := []store.Row{
		{"id": "c1", "name": "Nordlys Shipping", "description": "refrigerated cargo logistics across the north sea", "tier": "enterprise"},
		{"id": "c2", "name": "Acme Bakery", "description": "retail bakery with subscription deliveries", "tier": "free"},
		{"id": "c3", "name": "Polar Logistics", "description": "freight operator at churn risk after contract loss", "tier": "enterprise"},
	}
	for _, r := range rows {
		if err := st.Upsert("Customer", r["id"].(string), r, store.SourcePipeline, store.System); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, ".fab"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveFile(filepath.Join(root, ".fab", "store.json")); err != nil {
		t.Fatal(err)
	}

	// 4. Backfill embeddings through the embedding Function + local adapter.
	env = run("oag", "embed", "Customer", "--all")
	if data := env["data"].(map[string]any); data["embedded"].(float64) != 3 {
		t.Fatalf("embed: %v", data)
	}

	// 5. doctor: healthy — models match dimensions, retrievers compile,
	// embeddings current.
	env = run("oag", "doctor", "--assert-current")
	if data := env["data"].(map[string]any); data["findings"] != nil {
		t.Fatalf("doctor findings: %v", data["findings"])
	}

	// 6. Hybrid retrieval end to end: c3 carries both legs' signal.
	env = run("oag", "retriever", "test", "find_accounts", "--query", "logistics at churn risk")
	results := env["data"].(map[string]any)["results"].([]any)
	if len(results) == 0 {
		t.Fatal("retriever returned nothing")
	}
	top := results[0].(map[string]any)
	if top["id"] != "c3" {
		t.Fatalf("top hit = %v, want c3", top["id"])
	}
	props := top["properties"].(map[string]any)
	if _, leaked := props["description"]; leaked {
		t.Fatal("projection leaked an undeclared property")
	}

	// 7. The retriever is agent-visible over MCP (elo_oag.md §14).
	env = run("mcp", "retrievers")
	views := env["data"].([]any)
	if len(views) != 1 || views[0].(map[string]any)["name"] != "find_accounts" {
		t.Fatalf("mcp retrievers: %v", views)
	}

	// 8. The snapshot is listed with its tag.
	env = run("schema", "list")
	if !strings.Contains(string(mustJSON(t, env)), "1.0.0") {
		t.Fatalf("schema list missing the published version: %v", env)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
