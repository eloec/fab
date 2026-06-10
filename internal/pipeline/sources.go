package pipeline

import (
	"context"
	"sort"
	"sync"
)

// SliceSource serves a fixed list of rows. Used by tests and by `fab pipeline
// run --fixture` for replays.
type SliceSource struct {
	Rows []map[string]any
}

// Fetch returns a copy of Rows.
func (s SliceSource) Fetch(_ context.Context) ([]map[string]any, error) {
	out := make([]map[string]any, len(s.Rows))
	for i, r := range s.Rows {
		cp := make(map[string]any, len(r))
		for k, v := range r {
			cp[k] = v
		}
		out[i] = cp
	}
	return out, nil
}

// MemorySink stores rows in memory keyed by (objectType, id). Used by tests.
type MemorySink struct {
	mu   sync.Mutex
	data map[string]map[string]map[string]any // objectType → id → row
}

// NewMemorySink returns an empty MemorySink.
func NewMemorySink() *MemorySink {
	return &MemorySink{data: map[string]map[string]map[string]any{}}
}

// Upsert writes one row.
func (s *MemorySink) Upsert(_ context.Context, objectType string, row map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket, ok := s.data[objectType]
	if !ok {
		bucket = map[string]map[string]any{}
		s.data[objectType] = bucket
	}
	id := primaryKey(row)
	bucket[id] = row
	return nil
}

// Replace clears bucket and writes rows.
func (s *MemorySink) Replace(_ context.Context, objectType string, rows []map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket := map[string]map[string]any{}
	s.data[objectType] = bucket
	for _, r := range rows {
		id := primaryKey(r)
		bucket[id] = r
	}
	return nil
}

// Lookup implements ReadingSink.
func (s *MemorySink) Lookup(_ context.Context, objectType, id string) (map[string]any, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.data[objectType][id]
	return row, ok, nil
}

// Delete implements DeletingSink.
func (s *MemorySink) Delete(_ context.Context, objectType, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data[objectType], id)
	return nil
}

// IDs implements DeletingSink.
func (s *MemorySink) IDs(_ context.Context, objectType string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.data[objectType]))
	for id := range s.data[objectType] {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

// Get returns the row stored at (objectType, id) or nil if absent.
func (s *MemorySink) Get(objectType, id string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data[objectType][id]
}

// Count returns the number of rows stored for objectType.
func (s *MemorySink) Count(objectType string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.data[objectType])
}
