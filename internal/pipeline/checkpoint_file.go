package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// FileCheckpoints is a JSON-file CheckpointStore so consecutive CLI
// invocations (`fab pipeline replay`) share offsets. The production
// deployment stores checkpoints in the ontology registry DB
// (elo_pipelines.md §7); this is the dev-foundry stand-in.
type FileCheckpoints struct {
	Path string
	mu   sync.Mutex
}

// Load implements CheckpointStore. A missing checkpoint is "" with no error.
func (f *FileCheckpoints) Load(pipeline, group string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	if err != nil {
		return "", err
	}
	return m[pipeline][group], nil
}

// Save implements CheckpointStore.
func (f *FileCheckpoints) Save(pipeline, group, offset string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	if err != nil {
		return err
	}
	if m == nil {
		m = map[string]map[string]string{}
	}
	if m[pipeline] == nil {
		m[pipeline] = map[string]string{}
	}
	m[pipeline][group] = offset
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(f.Path, b, 0o644)
}

func (f *FileCheckpoints) load() (map[string]map[string]string, error) {
	b, err := os.ReadFile(f.Path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m map[string]map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}
