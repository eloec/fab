package ontology_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fab-oss/foundry/internal/ontology"
)

func writeYAML(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDirParsesEachKind(t *testing.T) {
	root := t.TempDir()
	writeYAML(t, filepath.Join(root, "objects/customer.yaml"), `apiVersion: fab/v1
kind: ObjectType
metadata: { name: Customer, layer: app }
spec:
  primaryKey: id
  properties:
    - { name: id, type: string }
    - { name: tier, type: enum, values: [free, pro] }
`)
	writeYAML(t, filepath.Join(root, "links/customer_orders.yaml"), `apiVersion: fab/v1
kind: LinkType
metadata: { name: CustomerOrders }
spec:
  source: { layer: app, type: Customer }
  target: { layer: app, type: Order }
  cardinality: one_to_many
`)
	writeYAML(t, filepath.Join(root, "actions/upgrade_tier.yaml"), `apiVersion: fab/v1
kind: ActionType
metadata: { name: UpgradeTier }
spec:
  target: Customer
  inputs: [{ name: tier, type: string }]
  writes: [tier]
`)
	layer, err := ontology.LoadDir(root)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(layer.ObjectTypes) != 1 {
		t.Errorf("ObjectTypes: got %d want 1", len(layer.ObjectTypes))
	}
	if len(layer.LinkTypes) != 1 {
		t.Errorf("LinkTypes: got %d want 1", len(layer.LinkTypes))
	}
	if len(layer.ActionTypes) != 1 {
		t.Errorf("ActionTypes: got %d want 1", len(layer.ActionTypes))
	}
}

func TestLoadDirRejectsUnknownKind(t *testing.T) {
	root := t.TempDir()
	writeYAML(t, filepath.Join(root, "x.yaml"), `apiVersion: fab/v1
kind: UnknownKind
metadata: { name: X }
spec: {}
`)
	if _, err := ontology.LoadDir(root); err == nil {
		t.Fatal("expected error for unknown kind")
	}
}

func TestSnapshotValidateCatchesUnresolvedTypeRef(t *testing.T) {
	snap := &ontology.Snapshot{
		Name: "t", Version: "1", CreatedAt: time.Now(),
		ObjectTypes: []ontology.ObjectType{{
			Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindObjectType, Metadata: ontology.Metadata{Name: "Customer"}},
			Spec:   ontology.ObjectTypeSpec{PrimaryKey: "id"},
		}},
		LinkTypes: []ontology.LinkType{{
			Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindLinkType, Metadata: ontology.Metadata{Name: "L"}},
			Spec:   ontology.LinkTypeSpec{Source: ontology.TypeRef{Type: "Customer"}, Target: ontology.TypeRef{Type: "Order"}},
		}},
	}
	if err := snap.Validate(); err == nil {
		t.Fatal("expected validation error for missing target type")
	}
}

func TestSnapshotValidateRequiresFunctionForFunctionWinsProperty(t *testing.T) {
	snap := &ontology.Snapshot{
		Name: "t", Version: "1", CreatedAt: time.Now(),
		ObjectTypes: []ontology.ObjectType{{
			Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindObjectType, Metadata: ontology.Metadata{Name: "Vessel"}},
			Spec: ontology.ObjectTypeSpec{
				PrimaryKey: "id",
				Properties: []ontology.Property{{Name: "risk_score", Type: "float", EditPolicy: "function_wins"}},
			},
		}},
	}
	if err := snap.Validate(); err == nil {
		t.Fatal("expected error: function_wins property has no owning function")
	}
}

func TestMemoryRegistryPublishImmutability(t *testing.T) {
	ctx := context.Background()
	r := ontology.NewMemoryRegistry()
	s1 := &ontology.Snapshot{Name: "x", Version: "1.0.0"}
	if err := r.Publish(ctx, s1); err != nil {
		t.Fatal(err)
	}
	// republish identical → ok
	if err := r.Publish(ctx, s1); err != nil {
		t.Fatalf("identical republish should be a no-op: %v", err)
	}
	// republish different content for the same version → error
	s2 := &ontology.Snapshot{Name: "x", Version: "1.0.0", Layers: []string{"meta-elo"}}
	if err := r.Publish(ctx, s2); err == nil {
		t.Fatal("expected immutability error on mutated republish")
	}
}

func TestMemoryRegistryTagAndResolve(t *testing.T) {
	ctx := context.Background()
	r := ontology.NewMemoryRegistry()
	if err := r.Publish(ctx, &ontology.Snapshot{Name: "x", Version: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Tag(ctx, "x", "prod", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	got, err := r.Resolve(ctx, "x", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "1.0.0" {
		t.Errorf("got version %s want 1.0.0", got.Version)
	}
}

func TestMergeWithEditsAppliesUserWinsAndPipelineWins(t *testing.T) {
	base := map[string]any{"email": "old@example.com", "tier": "pro"}
	edits := []ontology.EditEntry{
		{Property: "email", Value: "new@example.com"},
		{Property: "tier", Value: "enterprise"}, // pipeline_wins → ignored
	}
	got := ontology.MergeWithEdits(base, edits, func(p string) ontology.EditPolicy {
		if p == "email" {
			return ontology.EditPolicyUserWins
		}
		return ontology.EditPolicyPipelineWins
	})
	if got["email"] != "new@example.com" {
		t.Errorf("email: user_wins not applied, got %v", got["email"])
	}
	if got["tier"] != "pro" {
		t.Errorf("tier: pipeline_wins not preserved, got %v", got["tier"])
	}
}
