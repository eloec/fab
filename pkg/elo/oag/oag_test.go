package oag

import (
	"context"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/pkg/elo/store"
)

// oagSnapshot models the §1 example: Customer accounts with a vector
// property, doc chunks linked to contracts, and a permission boundary.
func oagSnapshot() *ontology.Snapshot {
	obj := func(name string, props ...ontology.Property) ontology.ObjectType {
		o := ontology.ObjectType{}
		o.Kind = ontology.KindObjectType
		o.Metadata.Name = name
		o.Spec.PrimaryKey = "id"
		o.Spec.Properties = append([]ontology.Property{{Name: "id", Type: "string"}}, props...)
		return o
	}
	customer := obj("Customer",
		ontology.Property{Name: "name", Type: "string", Indexed: true},
		ontology.Property{Name: "description", Type: "string", Indexed: true},
		ontology.Property{Name: "tier", Type: "string"},
		ontology.Property{Name: "fleet_id", Type: "string"},
		ontology.Property{Name: "name_embedding", Type: "vector", Dimensions: 64},
	)
	order := obj("Order",
		ontology.Property{Name: "amount", Type: "float"},
		ontology.Property{Name: "status", Type: "string"},
	)
	link := ontology.LinkType{}
	link.Kind = ontology.KindLinkType
	link.Metadata.Name = "customer_orders"
	link.Spec.Source = ontology.TypeRef{Type: "Customer"}
	link.Spec.Target = ontology.TypeRef{Type: "Order"}
	link.Spec.Cardinality = "one_to_many"

	embedFn := ontology.Function{}
	embedFn.Kind = ontology.KindFunction
	embedFn.Metadata.Name = "embed_customer"
	embedFn.Spec.Trigger.OnObjectUpdated = []ontology.TriggerObjectUpdate{
		{ObjectType: "Customer", Properties: []string{"name", "description"}},
	}
	embedFn.Spec.Implementation = ontology.FunctionImpl{Adapter: "embedding", Model: "fab-local-embed"}
	embedFn.Spec.Input.Reads = []ontology.FunctionRead{
		{ObjectType: "Customer", Properties: []string{"name", "description"}},
	}
	embedFn.Spec.Output.Writes = []ontology.FunctionWrite{
		{ObjectType: "Customer", Property: "name_embedding", EditPolicy: "function_wins"},
	}

	retriever := ontology.Retriever{}
	retriever.Kind = ontology.KindRetriever
	retriever.Metadata.Name = "find_accounts"
	retriever.Spec.Description = "Find customer accounts relevant to a natural-language description."
	retriever.Spec.Objects = []ontology.RetrieverObject{
		{ObjectType: "Customer", Properties: []string{"id", "name", "tier"}},
		{ObjectType: "Order", Properties: []string{"id", "amount", "status"}},
	}
	retriever.Spec.Retrieve.Semantic = &ontology.RetrieverLeg{Property: "name_embedding", K: 5}
	retriever.Spec.Retrieve.Lexical = &ontology.RetrieverLeg{Property: "description", K: 5}
	retriever.Spec.Retrieve.Fusion = "rrf"
	retriever.Spec.Hydrate = &ontology.RetrieverHydrate{Traverse: []string{"customer_orders"}, Depth: 1}
	retriever.Spec.Returns = &ontology.RetrieverReturns{Properties: []string{"id", "name", "tier"}}

	return &ontology.Snapshot{
		Name: "acme", Version: "1.0.0",
		ObjectTypes: []ontology.ObjectType{customer, order},
		LinkTypes:   []ontology.LinkType{link},
		Functions:   []ontology.Function{embedFn},
		Retrievers:  []ontology.Retriever{retriever},
	}
}

func seedCustomers(t *testing.T, st *store.MemStore) {
	t.Helper()
	rows := []store.Row{
		{"id": "c1", "name": "Nordlys Shipping", "description": "logistics company moving refrigerated cargo across the north sea", "tier": "enterprise", "fleet_id": "f_1"},
		{"id": "c2", "name": "Acme Bakery", "description": "retail bakery chain with subscription bread deliveries", "tier": "free", "fleet_id": "f_2"},
		{"id": "c3", "name": "Polar Logistics", "description": "freight and logistics operator at churn risk after contract loss", "tier": "enterprise", "fleet_id": "f_1"},
	}
	for _, r := range rows {
		if err := st.Upsert("Customer", r["id"].(string), r, store.SourcePipeline, store.System); err != nil {
			t.Fatal(err)
		}
	}
}

func setup(t *testing.T) (*store.MemStore, *EmbedRuntime, *Engine) {
	t.Helper()
	snap := oagSnapshot()
	st := store.NewMemStore(snap)
	NewFunnel(st)
	embedder := LocalEmbedder{Dims: 64}
	rt := &EmbedRuntime{Store: st, Embedder: embedder}
	rt.Bind(snap)
	eng := &Engine{Store: st, Embedder: embedder}
	return st, rt, eng
}

func TestEmbeddingLifecycle(t *testing.T) {
	st, rt, _ := setup(t)
	seedCustomers(t, st) // Bind() embeds on write — the trigger path

	vec, ok := st.Vector("Customer", "c1", "name_embedding")
	if !ok || len(vec) != 64 {
		t.Fatalf("trigger did not embed c1: ok=%v len=%d", ok, len(vec))
	}
	meta, _ := st.VectorMetaFor("Customer", "c1", "name_embedding")
	if meta.Model != "fab-local-embed" || meta.ContentHash == "" {
		t.Errorf("provenance not stamped: %+v", meta)
	}

	// --stale: nothing changed → everything skipped
	fn := embeddingFunctions(st.Snapshot())[0]
	embedded, skipped, err := rt.EmbedAll(context.Background(), fn, true)
	if err != nil || embedded != 0 || skipped != 3 {
		t.Errorf("stale pass: embedded=%d skipped=%d err=%v", embedded, skipped, err)
	}

	// changing a non-source property must NOT re-embed (trigger property filter)
	before, _ := st.VectorMetaFor("Customer", "c1", "name_embedding")
	_ = st.Upsert("Customer", "c1", store.Row{"tier": "pro"}, store.SourcePipeline, store.System)
	after, _ := st.VectorMetaFor("Customer", "c1", "name_embedding")
	if before.ContentHash != after.ContentHash {
		t.Error("re-embedded on a non-source property change")
	}

	// changing a source property re-embeds
	_ = st.Upsert("Customer", "c1", store.Row{"description": "now also handles dry bulk"}, store.SourcePipeline, store.System)
	after2, _ := st.VectorMetaFor("Customer", "c1", "name_embedding")
	if after2.ContentHash == after.ContentHash {
		t.Error("source property change did not re-embed")
	}
}

func TestChunking(t *testing.T) {
	none := Chunk("hello world", nil)
	if len(none) != 1 || none[0] != "hello world" {
		t.Errorf("none chunking: %v", none)
	}
	text := strings.Repeat("alpha beta gamma delta. ", 100) // 400 tokens
	chunks := Chunk(text, &ontology.ChunkingSpec{Strategy: "sentence", Size: 100, Overlap: 10})
	if len(chunks) < 3 {
		t.Errorf("expected multiple chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		if n := len(strings.Fields(c)); n > 115 {
			t.Errorf("chunk %d has %d tokens (size 100 + overlap 10)", i, n)
		}
	}
}

func TestFunnelIncrementalAndRebuild(t *testing.T) {
	st, _, _ := setup(t)
	seedCustomers(t, st)
	f := NewFunnel(st) // fresh funnel: empty until writes or rebuild
	f.Rebuild("Customer")

	hits := f.Match("Customer", "description", "logistics", nil, 10)
	if len(hits) != 2 {
		t.Fatalf("rebuild index: got %d hits, want 2 (c1, c3)", len(hits))
	}

	// incremental: an update reindexes just that object
	_ = st.Upsert("Customer", "c2", store.Row{"description": "bakery turned logistics startup"}, store.SourcePipeline, store.System)
	hits = f.Match("Customer", "description", "logistics", nil, 10)
	if len(hits) != 3 {
		t.Errorf("incremental index: got %d hits, want 3", len(hits))
	}

	// candidates bound the search (the symbolic pre-filter)
	hits = f.Match("Customer", "description", "logistics", map[string]bool{"c3": true}, 10)
	if len(hits) != 1 || hits[0].ID != "c3" {
		t.Errorf("candidate-bounded match: %v", hits)
	}
}

func TestRetrieverEndToEnd(t *testing.T) {
	st, _, eng := setup(t)
	seedCustomers(t, st)

	// link an order so hydration has something to pull
	_ = st.Upsert("Order", "o1", store.Row{"id": "o1", "amount": 12000.0, "status": "open"}, store.SourcePipeline, store.System)
	_ = st.Link("customer_orders", "c3", "o1")

	compiled, err := CompileAll(st.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	c := compiled["find_accounts"]
	if c == nil || c.Version != "1.0.0" {
		t.Fatalf("compiled retriever missing or unpinned: %+v", c)
	}

	got, err := eng.Execute(context.Background(), c, Request{
		Query: "logistics companies at churn risk",
		Actor: store.System,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("retriever returned nothing")
	}
	// c3's description carries both "logistics" and "churn" — RRF must rank it first.
	if got[0].ID != "c3" {
		t.Errorf("top hit = %s, want c3 (got %+v)", got[0].ID, got)
	}
	// projection: only the declared returns properties
	if _, ok := got[0].Properties["fleet_id"]; ok {
		t.Error("projection leaked an undeclared property")
	}
	if got[0].Properties["name"] != "Polar Logistics" {
		t.Errorf("projected name = %v", got[0].Properties["name"])
	}
	// hydration: c3's open order came along via the typed link
	orders := got[0].Linked["customer_orders"]
	if len(orders) != 1 || orders[0].Properties["status"] != "open" {
		t.Errorf("hydration: %+v", got[0].Linked)
	}
}

func TestRetrieverPermissionScoped(t *testing.T) {
	snap := oagSnapshot()
	pol := ontology.AccessPolicy{}
	pol.Kind = ontology.KindAccessPolicy
	pol.Metadata.Name = "customer_access"
	pol.Spec.ObjectType = "Customer"
	pol.Spec.Rules = []ontology.AccessRule{
		{Role: "fleet_manager", Operations: []string{"read"}, RowFilter: "object.fleet_id = actor.fleet_id"},
	}
	snap.AccessPolicies = []ontology.AccessPolicy{pol}

	st := store.NewMemStore(snap)
	NewFunnel(st)
	embedder := LocalEmbedder{Dims: 64}
	(&EmbedRuntime{Store: st, Embedder: embedder}).Bind(snap)
	eng := &Engine{Store: st, Embedder: embedder}
	seedCustomers(t, st)

	compiled, _ := CompileAll(st.Snapshot())
	manager := store.Actor{ID: "m", Roles: []string{"fleet_manager"}, Attrs: map[string]any{"fleet_id": "f_2"}}
	got, err := eng.Execute(context.Background(), compiled["find_accounts"], Request{
		Query: "logistics", Actor: manager,
	})
	if err != nil {
		t.Fatal(err)
	}
	// f_2 holds only c2 — c1/c3 are invisible no matter how well they match.
	for _, o := range got {
		if o.ID != "c2" {
			t.Errorf("permission scope leaked %s to a fleet_manager of f_2", o.ID)
		}
	}
}

func TestSemanticOnlyAndKOverride(t *testing.T) {
	st, _, eng := setup(t)
	seedCustomers(t, st)
	r := st.Snapshot().Retrievers[0]
	r.Spec.Retrieve.Fusion = "semantic_only"
	c, err := CompileRetriever(st.Snapshot(), r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := eng.Execute(context.Background(), c, Request{Query: "refrigerated cargo shipping", K: 1, Actor: store.System})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Errorf("k override: got %d rows", len(got))
	}
}
