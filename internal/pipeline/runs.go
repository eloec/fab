package pipeline

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// This file backs `fab pipeline status` and `fab pipeline show` from
// elo_pipelines.md §8 and §11: every pipeline run is recorded with a run_id,
// trigger, and the structured Result counters.

// RunRecord is one recorded pipeline run.
type RunRecord struct {
	RunID   string `json:"run_id"`
	Trigger string `json:"trigger"` // "on_demand" | "schedule" | "streaming" | "replay" | ...
	Result  Result `json:"result"`
}

// NewRunID returns a random 16-hex-char run identifier.
func NewRunID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("pipeline: run id entropy: %v", err)) // crypto/rand never fails on supported platforms
	}
	return hex.EncodeToString(b)
}

// RunStore records pipeline runs.
type RunStore interface {
	Record(r RunRecord) error
	List() ([]RunRecord, error)
	ForPipeline(name string) ([]RunRecord, error)
	// Get matches a full run_id or a unique prefix.
	Get(runID string) (RunRecord, bool, error)
}

// MemoryRunStore is the in-memory RunStore.
type MemoryRunStore struct {
	mu   sync.Mutex
	runs []RunRecord
}

// NewMemoryRunStore returns an empty store.
func NewMemoryRunStore() *MemoryRunStore { return &MemoryRunStore{} }

// Record implements RunStore.
func (m *MemoryRunStore) Record(r RunRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs = append(m.runs, r)
	return nil
}

// List implements RunStore — runs sorted by start time, oldest first.
func (m *MemoryRunStore) List() ([]RunRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]RunRecord(nil), m.runs...)
	sortRuns(out)
	return out, nil
}

// ForPipeline implements RunStore.
func (m *MemoryRunStore) ForPipeline(name string) ([]RunRecord, error) {
	all, _ := m.List()
	return filterRuns(all, name), nil
}

// Get implements RunStore.
func (m *MemoryRunStore) Get(runID string) (RunRecord, bool, error) {
	all, _ := m.List()
	return findRun(all, runID)
}

// FileRunStore persists run records as a JSON array — it lets consecutive
// `fab pipeline run/status/show` invocations share history without a
// registry DB. The production deployment records runs via OTEL + the
// registry; this is the dev-foundry stand-in.
type FileRunStore struct {
	Path string
	mu   sync.Mutex
}

// Record implements RunStore.
func (f *FileRunStore) Record(r RunRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	runs, err := f.load()
	if err != nil {
		return err
	}
	runs = append(runs, r)
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(runs, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(f.Path, b, 0o644)
}

// List implements RunStore.
func (f *FileRunStore) List() ([]RunRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	runs, err := f.load()
	if err != nil {
		return nil, err
	}
	sortRuns(runs)
	return runs, nil
}

// ForPipeline implements RunStore.
func (f *FileRunStore) ForPipeline(name string) ([]RunRecord, error) {
	all, err := f.List()
	if err != nil {
		return nil, err
	}
	return filterRuns(all, name), nil
}

// Get implements RunStore.
func (f *FileRunStore) Get(runID string) (RunRecord, bool, error) {
	all, err := f.List()
	if err != nil {
		return RunRecord{}, false, err
	}
	return findRun(all, runID)
}

func (f *FileRunStore) load() ([]RunRecord, error) {
	b, err := os.ReadFile(f.Path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var runs []RunRecord
	if err := json.Unmarshal(b, &runs); err != nil {
		return nil, fmt.Errorf("run store %s: %w", f.Path, err)
	}
	return runs, nil
}

func sortRuns(runs []RunRecord) {
	sort.SliceStable(runs, func(i, j int) bool {
		return runs[i].Result.StartedAt.Before(runs[j].Result.StartedAt)
	})
}

func filterRuns(all []RunRecord, pipeline string) []RunRecord {
	var out []RunRecord
	for _, r := range all {
		if r.Result.Pipeline == pipeline {
			out = append(out, r)
		}
	}
	return out
}

func findRun(all []RunRecord, runID string) (RunRecord, bool, error) {
	for _, r := range all {
		if r.RunID == runID {
			return r, true, nil
		}
	}
	// Unique-prefix match, like short git SHAs.
	var match *RunRecord
	for i := range all {
		if len(runID) >= 4 && len(all[i].RunID) >= len(runID) && all[i].RunID[:len(runID)] == runID {
			if match != nil {
				return RunRecord{}, false, fmt.Errorf("run id prefix %q is ambiguous", runID)
			}
			match = &all[i]
		}
	}
	if match != nil {
		return *match, true, nil
	}
	return RunRecord{}, false, nil
}
