package pipeline_test

import (
	"context"
	"testing"

	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/internal/pipeline"
)

func TestEngineRunsUpsertAndAppliesMapping(t *testing.T) {
	src := pipeline.SliceSource{Rows: []map[string]any{
		{"id": "c1", "email": "alice@example.com", "tier": "free"},
		{"id": "c2", "email": "bob@example.com", "tier": "pro"},
	}}
	sink := pipeline.NewMemorySink()
	p := &ontology.Pipeline{
		Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindPipeline, Metadata: ontology.Metadata{Name: "sync_customers"}},
		Spec: ontology.PipelineSpec{
			Target: ontology.PipelineTarget{
				ObjectType: "Customer",
				Mapping:    map[string]string{"id": "source.id", "email": "source.email", "tier": "source.tier"},
			},
			Mode: "upsert",
		},
	}
	res, err := pipeline.Engine{Source: src, Sink: sink}.Run(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 2 || res.Upserted != 2 {
		t.Errorf("counts: %+v", res)
	}
	if got := sink.Get("Customer", "c1"); got["email"] != "alice@example.com" {
		t.Errorf("c1 email: %v", got["email"])
	}
}

func TestEngineRespectsEditPolicyOnMerge(t *testing.T) {
	src := pipeline.SliceSource{Rows: []map[string]any{
		{"id": "c1", "email": "from-pipeline@example.com", "tier": "free"},
	}}
	sink := pipeline.NewMemorySink()
	p := &ontology.Pipeline{
		Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindPipeline, Metadata: ontology.Metadata{Name: "p"}},
		Spec: ontology.PipelineSpec{
			Target: ontology.PipelineTarget{ObjectType: "Customer"},
			Mode:   "upsert",
		},
	}
	policy := func(_, prop string) ontology.EditPolicy {
		switch prop {
		case "email":
			return ontology.EditPolicyUserWins
		case "tier":
			return ontology.EditPolicyPipelineWins
		}
		return ontology.EditPolicyPipelineWins
	}
	edits := func(_ context.Context, _, id string) ([]ontology.EditEntry, error) {
		if id == "c1" {
			return []ontology.EditEntry{{ObjectID: id, Property: "email", Value: "user-corrected@example.com"}}, nil
		}
		return nil, nil
	}
	if _, err := (pipeline.Engine{
		Source: src, Sink: sink,
		EditPolicyForProperty: policy,
		EditsForObject:        edits,
	}).Run(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	got := sink.Get("Customer", "c1")
	if got["email"] != "user-corrected@example.com" {
		t.Errorf("user_wins not applied: %v", got["email"])
	}
	if got["tier"] != "free" {
		t.Errorf("pipeline_wins lost: %v", got["tier"])
	}
}

func TestEngineReplaceModeReplacesSink(t *testing.T) {
	sink := pipeline.NewMemorySink()
	if err := sink.Upsert(context.Background(), "Customer", map[string]any{"id": "old", "email": "stale@"}); err != nil {
		t.Fatal(err)
	}
	src := pipeline.SliceSource{Rows: []map[string]any{
		{"id": "c1", "email": "fresh@"},
	}}
	p := &ontology.Pipeline{
		Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindPipeline, Metadata: ontology.Metadata{Name: "p"}},
		Spec: ontology.PipelineSpec{
			Target: ontology.PipelineTarget{ObjectType: "Customer", Mapping: map[string]string{"id": "source.id", "email": "source.email"}},
			Mode:   "replace",
		},
	}
	if _, err := (pipeline.Engine{Source: src, Sink: sink}).Run(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if sink.Get("Customer", "old") != nil {
		t.Errorf("replace did not drop stale row")
	}
	if sink.Count("Customer") != 1 {
		t.Errorf("replace count: %d", sink.Count("Customer"))
	}
}
