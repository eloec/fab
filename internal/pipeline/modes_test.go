package pipeline_test

import (
	"context"
	"testing"

	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/internal/pipeline"
)

func mkPipeline(name, mode string, mapping map[string]string) *ontology.Pipeline {
	return &ontology.Pipeline{
		Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindPipeline, Metadata: ontology.Metadata{Name: name}},
		Spec: ontology.PipelineSpec{
			Target: ontology.PipelineTarget{ObjectType: "Customer", Mapping: mapping},
			Mode:   mode,
		},
	}
}

func TestEngineAppendModeOnlyInsertsNewRows(t *testing.T) {
	sink := pipeline.NewMemorySink()
	if err := sink.Upsert(context.Background(), "Customer", map[string]any{"id": "c1", "email": "existing@"}); err != nil {
		t.Fatal(err)
	}
	src := pipeline.SliceSource{Rows: []map[string]any{
		{"id": "c1", "email": "changed@"}, // exists → skipped, never overwritten
		{"id": "c2", "email": "new@"},
	}}
	res, err := pipeline.Engine{Source: src, Sink: sink}.Run(context.Background(), mkPipeline("p", "append", nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Upserted != 1 || res.Skipped != 1 {
		t.Errorf("counters: %+v", res)
	}
	if got := sink.Get("Customer", "c1"); got["email"] != "existing@" {
		t.Errorf("append overwrote existing row: %v", got)
	}
	if got := sink.Get("Customer", "c2"); got == nil || got["email"] != "new@" {
		t.Errorf("append did not insert new row: %v", got)
	}
}

func TestEngineDeleteMissingModeDeletesAbsentRows(t *testing.T) {
	sink := pipeline.NewMemorySink()
	ctx := context.Background()
	for _, id := range []string{"c1", "c2", "stale"} {
		if err := sink.Upsert(ctx, "Customer", map[string]any{"id": id, "email": id + "@"}); err != nil {
			t.Fatal(err)
		}
	}
	src := pipeline.SliceSource{Rows: []map[string]any{
		{"id": "c1", "email": "c1@"},     // unchanged → skipped
		{"id": "c2", "email": "c2-new@"}, // changed → upserted
		{"id": "c3", "email": "c3@"},     // new → upserted
	}}
	res, err := pipeline.Engine{Source: src, Sink: sink}.Run(ctx, mkPipeline("p", "delete-missing", nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Upserted != 2 || res.Skipped != 1 || res.Deleted != 1 {
		t.Errorf("counters: %+v", res)
	}
	if sink.Get("Customer", "stale") != nil {
		t.Error("delete-missing kept a row absent from the source batch")
	}
	if sink.Count("Customer") != 3 {
		t.Errorf("count = %d, want 3", sink.Count("Customer"))
	}
}

func TestEngineUpsertCountsSkippedUnchangedRows(t *testing.T) {
	sink := pipeline.NewMemorySink()
	ctx := context.Background()
	if err := sink.Upsert(ctx, "Customer", map[string]any{"id": "c1", "email": "same@"}); err != nil {
		t.Fatal(err)
	}
	src := pipeline.SliceSource{Rows: []map[string]any{
		{"id": "c1", "email": "same@"},
		{"id": "c2", "email": "fresh@"},
	}}
	res, err := pipeline.Engine{Source: src, Sink: sink}.Run(ctx, mkPipeline("p", "upsert", nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != 1 || res.Upserted != 1 {
		t.Errorf("counters: %+v", res)
	}
}

func TestEngineCountsConflictsWhereEditWon(t *testing.T) {
	sink := pipeline.NewMemorySink()
	src := pipeline.SliceSource{Rows: []map[string]any{
		{"id": "c1", "email": "pipeline@", "tier": "free"},
		{"id": "c2", "email": "agrees@", "tier": "pro"},
	}}
	policy := func(_, prop string) ontology.EditPolicy {
		if prop == "email" {
			return ontology.EditPolicyUserWins
		}
		return ontology.EditPolicyPipelineWins
	}
	edits := func(_ context.Context, _, id string) ([]ontology.EditEntry, error) {
		switch id {
		case "c1":
			return []ontology.EditEntry{
				{ObjectID: id, Property: "email", Value: "corrected@", EditedBy: "user:u1"}, // differs → conflict
				{ObjectID: id, Property: "tier", Value: "vip", EditedBy: "user:u1"},         // pipeline_wins → no conflict
			}, nil
		case "c2":
			return []ontology.EditEntry{
				{ObjectID: id, Property: "email", Value: "agrees@", EditedBy: "user:u2"}, // same value → no conflict
			}, nil
		}
		return nil, nil
	}
	res, err := pipeline.Engine{Source: src, Sink: sink, EditPolicyForProperty: policy, EditsForObject: edits}.
		Run(context.Background(), mkPipeline("p", "upsert", nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Conflicts != 1 {
		t.Errorf("conflicts = %d, want 1 (%+v)", res.Conflicts, res)
	}
	if got := sink.Get("Customer", "c1"); got["email"] != "corrected@" || got["tier"] != "free" {
		t.Errorf("merge result: %v", got)
	}
}

func TestEngineUnknownModeFails(t *testing.T) {
	_, err := pipeline.Engine{Source: pipeline.SliceSource{}, Sink: pipeline.NewMemorySink()}.
		Run(context.Background(), mkPipeline("p", "merge-magic", nil))
	if err == nil {
		t.Fatal("expected unknown-mode error")
	}
}
