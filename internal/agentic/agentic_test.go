package agentic_test

import (
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/agentic"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/ontology"
)

func TestOntologyTypeReturnsAllRelatedEntities(t *testing.T) {
	snap := &ontology.Snapshot{
		ObjectTypes: []ontology.ObjectType{
			{Header: ontology.Header{Metadata: ontology.Metadata{Name: "User", Layer: "meta-core"}},
				Spec: ontology.ObjectTypeSpec{
					Properties: []ontology.Property{{Name: "id", Type: "string"}},
				}},
		},
		Aspects: []ontology.Aspect{
			{Header: ontology.Header{Metadata: ontology.Metadata{Name: "UserAuthAspect", Layer: "meta-auth"}},
				Spec: ontology.AspectSpec{Extends: ontology.TypeRef{Type: "User"}}},
		},
		LinkTypes: []ontology.LinkType{
			{Header: ontology.Header{Metadata: ontology.Metadata{Name: "UserOrders"}},
				Spec: ontology.LinkTypeSpec{Source: ontology.TypeRef{Type: "User"}, Target: ontology.TypeRef{Type: "Order"}}},
		},
		ActionTypes: []ontology.ActionType{
			{Header: ontology.Header{Metadata: ontology.Metadata{Name: "DeactivateUser"}}, Spec: ontology.ActionTypeSpec{Target: "User"}},
		},
	}
	s := &agentic.Server{Snapshot: snap}
	v := s.OntologyType("User")
	if v == nil {
		t.Fatal("expected User view")
	}
	if v.Layer != "meta-core" {
		t.Errorf("layer: %s", v.Layer)
	}
	if len(v.Aspects) != 1 || v.Aspects[0] != "UserAuthAspect" {
		t.Errorf("aspects: %v", v.Aspects)
	}
	if len(v.Links) != 1 || v.Links[0] != "UserOrders" {
		t.Errorf("links: %v", v.Links)
	}
	if len(v.Actions) != 1 || v.Actions[0] != "DeactivateUser" {
		t.Errorf("actions: %v", v.Actions)
	}
}

func TestLayersDependentsTransitive(t *testing.T) {
	plan := &layer.Plan{
		Order: []*layer.Manifest{
			{Metadata: layer.ManifestMeta{Name: "meta-elo"}, Spec: layer.ManifestSpec{}},
			{Metadata: layer.ManifestMeta{Name: "meta-core"}, Spec: layer.ManifestSpec{DependsOn: []layer.Dep{{Name: "meta-elo"}}}},
			{Metadata: layer.ManifestMeta{Name: "meta-auth"}, Spec: layer.ManifestSpec{DependsOn: []layer.Dep{{Name: "meta-core"}}}},
			{Metadata: layer.ManifestMeta{Name: "your-app"}, Spec: layer.ManifestSpec{DependsOn: []layer.Dep{{Name: "meta-auth"}}}},
		},
	}
	s := &agentic.Server{Plan: plan}
	got := s.LayersDependents("meta-elo")
	want := []string{"meta-auth", "meta-core", "your-app"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d]=%s want %s", i, got[i], want[i])
		}
	}
}

func TestScaffoldLayerCLAUDEMDIncludesPrescriptiveSections(t *testing.T) {
	body := agentic.ScaffoldLayerCLAUDEMD("meta-marine", "AIS vessel tracking", []string{"meta-core", "meta-events"})
	for _, want := range []string{"# meta-marine", "AIS vessel tracking",
		"## What this layer owns", "## Extension points", "## Dependencies", "- meta-core", "## Do not"} {
		if !strings.Contains(body, want) {
			t.Errorf("CLAUDE.md missing %q", want)
		}
	}
}
