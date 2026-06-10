package osdk

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/ontology"
)

func testSnapshot() *ontology.Snapshot {
	obj := func(name, pk string, props ...ontology.Property) ontology.ObjectType {
		o := ontology.ObjectType{}
		o.Kind = ontology.KindObjectType
		o.Metadata.Name = name
		o.Metadata.Layer = "app"
		o.Spec.PrimaryKey = pk
		o.Spec.Properties = props
		return o
	}
	customer := obj("Customer", "id",
		ontology.Property{Name: "id", Type: "string"},
		ontology.Property{Name: "name", Type: "string", Indexed: true},
		ontology.Property{Name: "email", Type: "string", EditPolicy: "user_wins"},
		ontology.Property{Name: "tier", Type: "enum", Values: []string{"free", "pro"}},
		ontology.Property{Name: "risk_score", Type: "float", EditPolicy: "function_wins"},
		ontology.Property{Name: "password_hash", Type: "string"},
		ontology.Property{Name: "name_embedding", Type: "vector", Dimensions: 8},
	)
	order := obj("Order", "id",
		ontology.Property{Name: "id", Type: "string"},
		ontology.Property{Name: "amount", Type: "float"},
		ontology.Property{Name: "status", Type: "string"},
	)
	invoice := obj("Invoice", "id",
		ontology.Property{Name: "id", Type: "string"},
		ontology.Property{Name: "total", Type: "float"},
	)
	link := ontology.LinkType{}
	link.Kind = ontology.KindLinkType
	link.Metadata.Name = "customer_orders"
	link.Spec.Source = ontology.TypeRef{Type: "Customer"}
	link.Spec.Target = ontology.TypeRef{Type: "Order"}
	link.Spec.Cardinality = "one_to_many"

	upgrade := ontology.ActionType{}
	upgrade.Kind = ontology.KindActionType
	upgrade.Metadata.Name = "upgrade_tier"
	upgrade.Spec.Target = "Customer"
	upgrade.Spec.Inputs = []ontology.ActionInput{{Name: "tier", Type: "string"}}
	upgrade.Spec.Preconditions = []string{"current.tier != input.tier"}
	upgrade.Spec.Writes = []string{"tier"}

	riskFn := ontology.Function{}
	riskFn.Kind = ontology.KindFunction
	riskFn.Metadata.Name = "calc_risk"
	riskFn.Spec.Output.Writes = []ontology.FunctionWrite{{ObjectType: "Customer", Property: "risk_score"}}
	embedFn := ontology.Function{}
	embedFn.Kind = ontology.KindFunction
	embedFn.Metadata.Name = "embed_customer"
	embedFn.Spec.Output.Writes = []ontology.FunctionWrite{{ObjectType: "Customer", Property: "name_embedding"}}

	return &ontology.Snapshot{
		Name: "acme", Version: "1.3.0",
		ObjectTypes: []ontology.ObjectType{customer, order, invoice},
		LinkTypes:   []ontology.LinkType{link},
		ActionTypes: []ontology.ActionType{upgrade},
		Functions:   []ontology.Function{riskFn, embedFn},
	}
}

func generate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	g := Generator{
		Snapshot: testSnapshot(),
		AppName:  "customer-portal",
		Binds: Binds{
			Reads: []TypeBind{
				{Name: "Customer", Properties: []string{"id", "name", "email", "tier", "risk_score", "name_embedding"}},
				{Name: "Order"},
			},
			Writes:  []TypeBind{{Name: "Customer", Properties: []string{"email", "tier"}}},
			Actions: []string{"upgrade_tier"},
		},
		OutDir: dir,
	}
	if err := g.Generate(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "osdk.go"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGeneratedSurfaceIsTokenScoped(t *testing.T) {
	src := generate(t)

	for _, want := range []string{
		"type Customer struct {", "type Order struct {",
		"func (o *OSDK) Customers() *CustomerSet",
		"func (s *CustomerSet) TierEq(v string) *CustomerSet",
		"func (s *CustomerSet) RiskScoreGte(v float64) *CustomerSet",
		"func (s *CustomerSet) TraverseCustomerOrders() *OrderSet",
		"func (s *OrderSet) TraverseCustomerOrdersReverse() *CustomerSet",
		"func (o *OSDK) GetCustomer(id string)",
		"func (o *OSDK) UpdateCustomer(id string, w CustomerWrite) error",
		"func (o *OSDK) CustomerEditHistory(id, property string)",
		"func (s *CustomerSet) NearestNameEmbedding(vec []float32, k int) *CustomerSet",
		"func (s *CustomerSet) MatchName(query string) *CustomerSet",
		"type UpgradeTierInput struct {",
		"func (o *OSDK) UpgradeTier(objectID string, in UpgradeTierInput) error",
		`OntologyVersion = "1.3.0"`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("generated OSDK missing %q", want)
		}
	}

	// Token scoping (elo_apps.md §11): Invoice is unbound — it must not exist.
	if strings.Contains(src, "Invoice") {
		t.Error("unbound type Invoice leaked into the generated package")
	}
	// password_hash was not in the declared properties.
	if strings.Contains(src, "PasswordHash") || strings.Contains(src, "password_hash") {
		t.Error("undeclared property password_hash leaked into the generated package")
	}
	// Order is read-only — no write surface.
	if strings.Contains(src, "UpdateOrder") || strings.Contains(src, "OrderWrite") {
		t.Error("read-only type Order has a write surface")
	}
	// risk_score is function_wins — readable, never writable.
	if strings.Contains(src, "RiskScore *float64") {
		t.Error("function_wins property risk_score is writable")
	}
	// vectors never surface as struct fields
	if strings.Contains(src, "NameEmbedding []") {
		t.Error("vector property surfaced as a struct field")
	}
}

func TestGeneratedCodeParses(t *testing.T) {
	src := generate(t)
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "osdk.go", src, parser.AllErrors); err != nil {
		t.Fatalf("generated code does not parse: %v", err)
	}
}

func TestGenerateIsIdempotent(t *testing.T) {
	a := generate(t)
	b := generate(t)
	if a != b {
		t.Error("two runs with the same snapshot produced different output (design rule 8)")
	}
}

func TestUnknownBindFails(t *testing.T) {
	g := Generator{
		Snapshot: testSnapshot(),
		AppName:  "x",
		Binds:    Binds{Reads: []TypeBind{{Name: "Nope"}}},
		OutDir:   t.TempDir(),
	}
	if err := g.Generate(); err == nil {
		t.Fatal("binding an unknown type should fail at generation")
	}
}
