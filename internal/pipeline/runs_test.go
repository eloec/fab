package pipeline_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fab-oss/foundry/internal/pipeline"
)

func record(id, name, trigger string, at time.Time) pipeline.RunRecord {
	return pipeline.RunRecord{
		RunID:   id,
		Trigger: trigger,
		Result:  pipeline.Result{Pipeline: name, StartedAt: at, Fetched: 10, Upserted: 7, Skipped: 3},
	}
}

func runStoreContract(t *testing.T, store pipeline.RunStore) {
	t.Helper()
	base := time.Date(2026, 3, 15, 14, 0, 0, 0, time.UTC)
	for i, r := range []pipeline.RunRecord{
		record("aaaa1111bbbb2222", "sync_customers", "on_demand", base.Add(2*time.Minute)),
		record("cccc3333dddd4444", "sync_customers", "schedule", base),
		record("eeee5555ffff6666", "ingest_payments", "streaming", base.Add(time.Minute)),
	} {
		if err := store.Record(r); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	all, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].RunID != "cccc3333dddd4444" || all[2].RunID != "aaaa1111bbbb2222" {
		t.Errorf("list order: %+v", all)
	}
	mine, err := store.ForPipeline("sync_customers")
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 2 {
		t.Errorf("ForPipeline: %+v", mine)
	}
	got, ok, err := store.Get("eeee5555ffff6666")
	if err != nil || !ok || got.Trigger != "streaming" {
		t.Errorf("Get full id: %+v ok=%v err=%v", got, ok, err)
	}
	got, ok, err = store.Get("aaaa1111") // unique prefix
	if err != nil || !ok || got.Result.Pipeline != "sync_customers" {
		t.Errorf("Get prefix: %+v ok=%v err=%v", got, ok, err)
	}
	if _, ok, _ := store.Get("zzzz0000"); ok {
		t.Error("Get for unknown id should miss")
	}
}

func TestMemoryRunStore(t *testing.T) {
	runStoreContract(t, pipeline.NewMemoryRunStore())
}

func TestFileRunStorePersistsAcrossInstances(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".fab", "pipeline-runs.json")
	runStoreContract(t, &pipeline.FileRunStore{Path: path})

	// A fresh instance over the same file sees the history.
	fresh := &pipeline.FileRunStore{Path: path}
	all, err := fresh.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Errorf("persisted runs: %+v", all)
	}
}

func TestFileCheckpointsPersistAcrossInstances(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".fab", "checkpoints.json")
	cp := &pipeline.FileCheckpoints{Path: path}
	if off, err := cp.Load("p", "g"); err != nil || off != "" {
		t.Fatalf("empty load: %q %v", off, err)
	}
	if err := cp.Save("p", "g", "0042"); err != nil {
		t.Fatal(err)
	}
	fresh := &pipeline.FileCheckpoints{Path: path}
	if off, _ := fresh.Load("p", "g"); off != "0042" {
		t.Errorf("offset = %q, want 0042", off)
	}
}

func TestNewRunIDIsUniqueEnough(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id := pipeline.NewRunID()
		if len(id) != 16 {
			t.Fatalf("run id %q length", id)
		}
		if seen[id] {
			t.Fatalf("duplicate run id %q", id)
		}
		seen[id] = true
	}
}
