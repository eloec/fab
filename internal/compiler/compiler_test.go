package compiler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/ontology"
)

func snap(version string, mutate func(*ontology.Snapshot)) *ontology.Snapshot {
	cust := ontology.ObjectType{}
	cust.Kind = ontology.KindObjectType
	cust.Metadata.Name = "Customer"
	cust.Metadata.Layer = "app"
	cust.Spec.PrimaryKey = "id"
	cust.Spec.Properties = []ontology.Property{
		{Name: "id", Type: "string"},
		{Name: "email", Type: "string", Unique: true, Indexed: true},
		{Name: "tier", Type: "enum", Values: []string{"free", "pro"}},
		{Name: "name_embedding", Type: "vector", Dimensions: 1536,
			Index: &ontology.VectorIndexSpec{Kind: "hnsw", M: 16, EfConstruction: 200, Metric: "cosine"}},
	}
	aspect := ontology.Aspect{}
	aspect.Kind = ontology.KindAspect
	aspect.Metadata.Name = "UserAuthAspect"
	aspect.Metadata.Layer = "meta-auth"
	aspect.Spec.Extends = ontology.TypeRef{Type: "Customer"}
	aspect.Spec.Properties = []ontology.Property{{Name: "last_login", Type: "timestamp", Nullable: true}}

	embed := ontology.Function{}
	embed.Kind = ontology.KindFunction
	embed.Metadata.Name = "embed_customer"
	embed.Spec.Implementation = ontology.FunctionImpl{Adapter: "embedding", Model: "text-embedding-3-small"}
	embed.Spec.Output.Writes = []ontology.FunctionWrite{{ObjectType: "Customer", Property: "name_embedding"}}

	q := ontology.Query{}
	q.Kind = ontology.KindQuery
	q.Metadata.Name = "churn_risk_customers"
	q.Spec.Parameters = []ontology.QueryParam{{Name: "threshold", Type: "float"}, {Name: "lookback_days", Type: "int"}}
	q.Spec.Implementation.SQL = "SELECT id FROM customer WHERE drop > {{threshold}} AND days <= {{lookback_days*2}}"

	s := &ontology.Snapshot{Name: "acme", Version: version,
		ObjectTypes: []ontology.ObjectType{cust},
		Aspects:     []ontology.Aspect{aspect},
		Functions:   []ontology.Function{embed},
		Queries:     []ontology.Query{q},
	}
	if mutate != nil {
		mutate(s)
	}
	return s
}

func TestGenerateDDL(t *testing.T) {
	ddl := GenerateDDL(snap("1.0.0", nil))
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS customer (",
		"email", "UNIQUE",
		"CHECK (tier IN ('free', 'pro'))",
		"last_login", // aspect property merged into the base table (P4)
		"customer_edits",
		"customer_edit_history",
		"CREATE TABLE IF NOT EXISTS customer_embeddings (",
		"name_embedding vector(1536)",
		"USING hnsw (name_embedding vector_cosine_ops) WITH (m = 16, ef_construction = 200)",
		"ont_audit_log",
	} {
		if !strings.Contains(ddl, want) {
			t.Errorf("DDL missing %q\n%s", want, ddl)
		}
	}
	if strings.Contains(strings.Split(ddl, "customer_embeddings")[0], "vector(1536)") {
		t.Error("vector column leaked into the base table — must live in the sidecar only")
	}
}

func TestCompileQueries(t *testing.T) {
	qs, err := CompileQueries(snap("1.3.0", nil))
	if err != nil {
		t.Fatal(err)
	}
	if sql := qs["customer_find_by_id_v1_3_0"]; !strings.Contains(sql, "WHERE id = $1") {
		t.Errorf("find_by_id: %q", sql)
	}
	if sql := qs["customer_find_by_email_v1_3_0"]; sql == "" {
		t.Error("indexed property did not get a finder")
	}
	declared := qs["churn_risk_customers_v1_3_0"]
	if !strings.Contains(declared, "> $1") || !strings.Contains(declared, "($2*2)") {
		t.Errorf("declared query compiled wrong: %q", declared)
	}
	for k, sql := range qs {
		if strings.Contains(sql, "name_embedding") {
			t.Errorf("query %s selects a vector property", k)
		}
	}
}

func TestDiffClassification(t *testing.T) {
	base := snap("1.0.0", nil)
	head := snap("1.1.0", func(s *ontology.Snapshot) {
		// add a property (safe), remove email (breaking), change tier type (breaking)
		props := s.ObjectTypes[0].Spec.Properties
		var next []ontology.Property
		for _, p := range props {
			switch p.Name {
			case "email":
				continue
			case "tier":
				p.Type = "string"
				p.Values = nil
			}
			next = append(next, p)
		}
		next = append(next, ontology.Property{Name: "risk_label", Type: "string", Nullable: true})
		s.ObjectTypes[0].Spec.Properties = next
	})
	changes := Diff(base, head)
	got := map[string]ChangeClass{}
	for _, c := range changes {
		got[c.Kind+":"+c.Property] = c.Class
	}
	if got["add_property:risk_label"] != Safe {
		t.Errorf("add property should be safe: %v", got)
	}
	if got["remove_property:email"] != Breaking {
		t.Errorf("remove property should break: %v", got)
	}
	if got["change_property_type:tier"] != Breaking {
		t.Errorf("type change should break: %v", got)
	}
	if !HasBreaking(changes) {
		t.Error("HasBreaking = false")
	}

	report := Compat(base, head, AppBinds{"my-app": {"Customer"}})
	if !report.Breaking || len(report.Affected) == 0 {
		t.Errorf("compat report incomplete: %+v", report)
	}
	if !strings.Contains(report.Format(), "affected apps: my-app") {
		t.Error("formatted report missing affected apps")
	}
}

func TestWriteMigrations(t *testing.T) {
	dir := t.TempDir()
	base := snap("1.0.0", nil)
	head := snap("1.1.0", func(s *ontology.Snapshot) {
		s.ObjectTypes[0].Spec.Properties = append(s.ObjectTypes[0].Spec.Properties,
			ontology.Property{Name: "phone", Type: "string", Nullable: true})
	})
	files, err := WriteMigrations(dir, "add_phone", Diff(base, head))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || !strings.HasSuffix(files[0], "0001_add_phone.sql") {
		t.Fatalf("files = %v", files)
	}
	b, _ := os.ReadFile(files[0])
	if !strings.Contains(string(b), "ADD COLUMN IF NOT EXISTS phone TEXT") {
		t.Errorf("migration content: %s", b)
	}
	// second migration numbers after the first
	head2 := snap("1.2.0", func(s *ontology.Snapshot) {
		s.ObjectTypes[0].Spec.Properties = append(s.ObjectTypes[0].Spec.Properties,
			ontology.Property{Name: "fax", Type: "string", Nullable: true})
	})
	files2, err := WriteMigrations(dir, "add_fax", Diff(head, head2))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(files2[0]) != "0002_add_fax.sql" {
		t.Errorf("sequence: %v", files2)
	}
}

func TestValidateDeep(t *testing.T) {
	s := snap("1.0.0", func(s *ontology.Snapshot) {
		// a second function claiming the same vector property → contested
		dup := ontology.Function{}
		dup.Kind = ontology.KindFunction
		dup.Metadata.Name = "embed_customer_again"
		dup.Spec.Implementation = ontology.FunctionImpl{Adapter: "embedding", Model: "text-embedding-3-large"}
		dup.Spec.Output.Writes = []ontology.FunctionWrite{{ObjectType: "Customer", Property: "name_embedding"}}
		s.Functions = append(s.Functions, dup)

		r := ontology.Retriever{}
		r.Kind = ontology.KindRetriever
		r.Metadata.Name = "find_accounts"
		r.Spec.Objects = []ontology.RetrieverObject{{ObjectType: "Customer", Properties: []string{"id", "missing_prop"}}}
		r.Spec.Retrieve.Semantic = &ontology.RetrieverLeg{Property: "name_embedding", K: 20}
		s.Retrievers = append(s.Retrievers, r)
	})
	findings := ValidateDeep(s)
	codes := map[string]bool{}
	for _, f := range findings {
		codes[f.Code] = true
	}
	if !codes["FUNCTION_WINS_CONTESTED"] {
		t.Errorf("missing contested-owner finding: %+v", findings)
	}
	if !codes["RETRIEVER_UNKNOWN_PROPERTY"] {
		t.Errorf("missing retriever property finding: %+v", findings)
	}
	if !codes["EMBEDDING_DIMENSION_MISMATCH"] {
		// text-embedding-3-large is 3072 but the property declares 1536
		t.Errorf("missing dimension mismatch: %+v", findings)
	}
	if !HasErrors(findings) {
		t.Error("HasErrors = false")
	}
}

func TestGenerateProto(t *testing.T) {
	p := GenerateProto(snap("1.0.0", nil))
	for _, want := range []string{`syntax = "proto3"`, "package acme.v1;", "message Customer {", "string email", "string last_login"} {
		if !strings.Contains(p, want) {
			t.Errorf("proto missing %q\n%s", want, p)
		}
	}
	if strings.Contains(p, "name_embedding") {
		t.Error("vector property leaked into proto")
	}
}
