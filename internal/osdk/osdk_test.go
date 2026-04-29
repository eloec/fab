package osdk_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/app"
	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/internal/osdk"
)

func makeSnapshot() *ontology.Snapshot {
	return &ontology.Snapshot{
		Name: "acme", Version: "1.0.0",
		ObjectTypes: []ontology.ObjectType{
			{
				Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindObjectType, Metadata: ontology.Metadata{Name: "Customer"}},
				Spec: ontology.ObjectTypeSpec{PrimaryKey: "id",
					Properties: []ontology.Property{
						{Name: "id", Type: "string"},
						{Name: "email", Type: "string"},
						{Name: "created_at", Type: "timestamp"},
					}},
			},
			{
				Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindObjectType, Metadata: ontology.Metadata{Name: "Invoice"}},
				Spec: ontology.ObjectTypeSpec{PrimaryKey: "id"},
			},
		},
		ActionTypes: []ontology.ActionType{
			{
				Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindActionType, Metadata: ontology.Metadata{Name: "PlaceOrder"}},
				Spec:   ontology.ActionTypeSpec{Target: "Customer"},
			},
		},
	}
}

func TestGenerateProducesScopedGoFile(t *testing.T) {
	root := t.TempDir()
	a := &app.Manifest{
		APIVersion: "fab/v1", Kind: "App",
		Metadata: app.ManifestMeta{Name: "customer-portal"},
		Spec: app.ManifestSpec{
			Binds: &app.Binds{Reads: []string{"Customer"}, Actions: []string{"PlaceOrder"}},
		},
	}
	if err := (osdk.Generator{Snapshot: makeSnapshot(), App: a, Root: root}).Generate(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(root, "apps/customer-portal/osdk/osdk.go"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(body)
	if !strings.Contains(src, "type Customer struct") {
		t.Errorf("expected Customer type; got:\n%s", src)
	}
	if strings.Contains(src, "type Invoice struct") {
		t.Errorf("Invoice should not appear — not in binds.reads")
	}
	if !strings.Contains(src, "func PlaceOrder(") {
		t.Errorf("expected PlaceOrder action stub")
	}
	// Generated code must be syntactically valid Go.
	if _, err := parser.ParseFile(token.NewFileSet(), "osdk.go", body, parser.AllErrors); err != nil {
		t.Errorf("generated source does not parse: %v\n---\n%s", err, src)
	}
}

func TestGenerateRequiresBinds(t *testing.T) {
	root := t.TempDir()
	a := &app.Manifest{APIVersion: "fab/v1", Kind: "App", Metadata: app.ManifestMeta{Name: "x"}}
	if err := (osdk.Generator{Snapshot: makeSnapshot(), App: a, Root: root}).Generate(); err == nil {
		t.Fatal("expected error for app with no binds")
	}
}
