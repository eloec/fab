package store

import (
	"encoding/json"
	"os"

	"github.com/fab-oss/foundry/internal/ontology"
)

// Dev-store persistence. The in-process MemStore can dump and restore its
// full state as JSON so the generated OSDK's local runtime keeps data across
// process restarts (FAB_STORE_FILE). This is the dev/test storage path; the
// production path is the PostgreSQL backend behind the same engine boundary
// (elo_ontology.md §18).

type dumpDoc struct {
	Tables  map[string]map[string]Row                             `json:"tables"`
	Edits   map[string]map[string]map[string][]ontology.EditEntry `json:"edits"`
	Links   map[string]map[string][]string                        `json:"links"`
	Vectors map[string]map[string]map[string][]float32            `json:"vectors"`
	VMeta   map[string]map[string]map[string]VectorMeta           `json:"vector_meta"`
	Audit   []AuditEntry                                          `json:"audit"`
}

// Dump serializes the store's full state.
func (s *MemStore) Dump() ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return json.MarshalIndent(dumpDoc{
		Tables: s.tables, Edits: s.edits, Links: s.links,
		Vectors: s.vectors, VMeta: s.vmeta, Audit: s.audit,
	}, "", "  ")
}

// Restore replaces the store's state with a previous Dump.
func (s *MemStore) Restore(b []byte) error {
	var doc dumpDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if doc.Tables != nil {
		s.tables = doc.Tables
	}
	if doc.Edits != nil {
		s.edits = doc.Edits
	}
	if doc.Links != nil {
		s.links = doc.Links
	}
	if doc.Vectors != nil {
		s.vectors = doc.Vectors
	}
	if doc.VMeta != nil {
		s.vmeta = doc.VMeta
	}
	s.audit = doc.Audit
	return nil
}

// SaveFile dumps to path.
func (s *MemStore) SaveFile(path string) error {
	b, err := s.Dump()
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// LoadFile restores from path; a missing file is not an error (fresh store).
func (s *MemStore) LoadFile(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return s.Restore(b)
}
