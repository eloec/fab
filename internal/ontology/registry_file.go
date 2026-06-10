package ontology

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// FileRegistry is the persistent Registry the CLI uses (elo_ontology.md §7).
// Snapshots, tags, compiled queries, and deprecation state live under
// .fab/registry/ so `fab schema publish` in one invocation is visible to
// `fab schema tag` in the next. The layout is one JSON document per snapshot
// version — immutable once written — plus a small mutable tags file:
//
//	.fab/registry/<name>/
//	├── snapshots/1.3.0.json     (immutable)
//	├── queries/1.3.0.json       (compiled query modules for that version)
//	├── tags.json                (tag → version + promotion history)
//	└── lifecycle.json           (deprecation / retirement state, elo_osdk.md §7)
type FileRegistry struct {
	Dir string // usually <foundry root>/.fab/registry
	mu  sync.Mutex
}

// NewFileRegistry returns a registry rooted at dir.
func NewFileRegistry(dir string) *FileRegistry { return &FileRegistry{Dir: dir} }

// tagsFile is the persisted tag state. History records every previous version
// a tag pointed at, newest last — `fab schema rollback` pops it.
type tagsFile struct {
	Tags    map[string]string   `json:"tags"`
	History map[string][]string `json:"history"`
}

// LifecycleState records deprecation/retirement per version (elo_osdk.md §7).
type LifecycleState struct {
	Status      string    `json:"status"` // deprecated | retired
	EffectiveAt time.Time `json:"effective_at"`
	Note        string    `json:"note,omitempty"`
}

func (r *FileRegistry) nameDir(name string) string { return filepath.Join(r.Dir, name) }

// snapshotDoc mirrors Snapshot's MarshalJSON layout for symmetric decoding.
type snapshotDoc struct {
	Name           string         `json:"name"`
	Version        string         `json:"version"`
	SHA            string         `json:"sha"`
	GitRef         string         `json:"git_ref,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	Layers         []string       `json:"layers"`
	ObjectTypes    []ObjectType   `json:"object_types"`
	LinkTypes      []LinkType     `json:"link_types"`
	Interfaces     []Interface    `json:"interfaces"`
	Aspects        []Aspect       `json:"aspects"`
	ActionTypes    []ActionType   `json:"action_types"`
	AccessPolicies []AccessPolicy `json:"access_policies"`
	Functions      []Function     `json:"functions"`
	Pipelines      []Pipeline     `json:"pipelines"`
	Queries        []Query        `json:"queries"`
	Hooks          []Hook         `json:"hooks"`
	Retrievers     []Retriever    `json:"retrievers"`
}

func docToSnapshot(d snapshotDoc) *Snapshot {
	return &Snapshot{
		Name: d.Name, Version: d.Version, GitRef: d.GitRef, CreatedAt: d.CreatedAt, Layers: d.Layers,
		ObjectTypes: d.ObjectTypes, LinkTypes: d.LinkTypes, Interfaces: d.Interfaces,
		Aspects: d.Aspects, ActionTypes: d.ActionTypes, AccessPolicies: d.AccessPolicies,
		Functions: d.Functions, Pipelines: d.Pipelines, Queries: d.Queries,
		Hooks: d.Hooks, Retrievers: d.Retrievers,
	}
}

// Publish writes the snapshot document. Immutable: republishing the same
// version with different content is an error (elo_ontology.md §8).
func (r *FileRegistry) Publish(_ context.Context, snap *Snapshot) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	dir := filepath.Join(r.nameDir(snap.Name), "snapshots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, snap.Version+".json")
	if existing, err := r.readSnapshot(snap.Name, snap.Version); err == nil {
		if existing.Digest() != snap.Digest() {
			return fmt.Errorf("registry: %s:%s is published and immutable; bump the version", snap.Name, snap.Version)
		}
		return nil
	}
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func (r *FileRegistry) readSnapshot(name, version string) (*Snapshot, error) {
	b, err := os.ReadFile(filepath.Join(r.nameDir(name), "snapshots", version+".json"))
	if err != nil {
		return nil, ErrNotFound
	}
	var doc snapshotDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("registry: corrupt snapshot %s:%s: %w", name, version, err)
	}
	return docToSnapshot(doc), nil
}

// GetVersion returns the pinned snapshot.
func (r *FileRegistry) GetVersion(_ context.Context, name, version string) (*Snapshot, error) {
	return r.readSnapshot(name, version)
}

// Resolve follows a tag (elo_ontology.md §8 — runtime resolution).
func (r *FileRegistry) Resolve(ctx context.Context, name, tag string) (*Snapshot, error) {
	tf, err := r.readTags(name)
	if err != nil {
		return nil, err
	}
	version, ok := tf.Tags[tag]
	if !ok {
		return nil, ErrNotFound
	}
	return r.GetVersion(ctx, name, version)
}

// Tag points tag at version, recording the previous target for rollback.
func (r *FileRegistry) Tag(_ context.Context, name, tag, version string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := r.readSnapshot(name, version); err != nil {
		return fmt.Errorf("registry: cannot tag %s as %q: version not published", version, tag)
	}
	tf, err := r.readTags(name)
	if err != nil {
		tf = &tagsFile{Tags: map[string]string{}, History: map[string][]string{}}
	}
	if prev, ok := tf.Tags[tag]; ok && prev != version {
		tf.History[tag] = append(tf.History[tag], prev)
	}
	tf.Tags[tag] = version
	return r.writeTags(name, tf)
}

// Promote atomically points the `to` tag at whatever the `from` tag resolves
// to (elo_ontology.md §8 — `fab schema promote staging prod`).
func (r *FileRegistry) Promote(ctx context.Context, name, from, to string) (string, error) {
	tf, err := r.readTags(name)
	if err != nil {
		return "", err
	}
	version, ok := tf.Tags[from]
	if !ok {
		return "", fmt.Errorf("registry: tag %q is not set", from)
	}
	return version, r.Tag(ctx, name, to, version)
}

// Rollback reverts a tag to its previous target (elo_ontology.md §8).
func (r *FileRegistry) Rollback(_ context.Context, name, tag string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tf, err := r.readTags(name)
	if err != nil {
		return "", err
	}
	hist := tf.History[tag]
	if len(hist) == 0 {
		return "", fmt.Errorf("registry: tag %q has no previous version to roll back to", tag)
	}
	prev := hist[len(hist)-1]
	tf.History[tag] = hist[:len(hist)-1]
	tf.Tags[tag] = prev
	return prev, r.writeTags(name, tf)
}

// List returns all published snapshots for name, newest version last
// (semver-ish string sort; precise ordering is the CLI's presentation concern).
func (r *FileRegistry) List(_ context.Context, name string) ([]*Snapshot, error) {
	dir := filepath.Join(r.nameDir(name), "snapshots")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	var versions []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			versions = append(versions, strings.TrimSuffix(e.Name(), ".json"))
		}
	}
	sort.Strings(versions)
	var out []*Snapshot
	for _, v := range versions {
		if s, err := r.readSnapshot(name, v); err == nil {
			out = append(out, s)
		}
	}
	return out, nil
}

// TagsFor returns the current tag map (for `fab schema list` output).
func (r *FileRegistry) TagsFor(name string) map[string]string {
	tf, err := r.readTags(name)
	if err != nil {
		return map[string]string{}
	}
	return tf.Tags
}

// Names lists every ontology name present in the registry.
func (r *FileRegistry) Names() []string {
	entries, err := os.ReadDir(r.Dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// SetCompiledQueries stores the compiled query module for one version
// (elo_osdk.md §5 — SQL lives in the registry, the OSDK holds versioned keys).
func (r *FileRegistry) SetCompiledQueries(name, version string, queries map[string]string) error {
	dir := filepath.Join(r.nameDir(name), "queries")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(queries, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, version+".json"), b, 0o644)
}

// CompiledQueries loads the query module for one version.
func (r *FileRegistry) CompiledQueries(name, version string) (map[string]string, error) {
	b, err := os.ReadFile(filepath.Join(r.nameDir(name), "queries", version+".json"))
	if err != nil {
		return nil, ErrNotFound
	}
	out := map[string]string{}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// SetLifecycle records deprecation/retirement for a version (elo_osdk.md §7).
func (r *FileRegistry) SetLifecycle(name, version string, st LifecycleState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	all, _ := r.readLifecycle(name)
	if all == nil {
		all = map[string]LifecycleState{}
	}
	all[version] = st
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(r.nameDir(name), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(r.nameDir(name), "lifecycle.json"), b, 0o644)
}

// Lifecycle returns the lifecycle state for one version, if any.
func (r *FileRegistry) Lifecycle(name, version string) (LifecycleState, bool) {
	all, err := r.readLifecycle(name)
	if err != nil {
		return LifecycleState{}, false
	}
	st, ok := all[version]
	return st, ok
}

func (r *FileRegistry) readLifecycle(name string) (map[string]LifecycleState, error) {
	b, err := os.ReadFile(filepath.Join(r.nameDir(name), "lifecycle.json"))
	if err != nil {
		return nil, err
	}
	out := map[string]LifecycleState{}
	return out, json.Unmarshal(b, &out)
}

func (r *FileRegistry) readTags(name string) (*tagsFile, error) {
	b, err := os.ReadFile(filepath.Join(r.nameDir(name), "tags.json"))
	if err != nil {
		return nil, ErrNotFound
	}
	var tf tagsFile
	if err := json.Unmarshal(b, &tf); err != nil {
		return nil, err
	}
	if tf.Tags == nil {
		tf.Tags = map[string]string{}
	}
	if tf.History == nil {
		tf.History = map[string][]string{}
	}
	return &tf, nil
}

func (r *FileRegistry) writeTags(name string, tf *tagsFile) error {
	if err := os.MkdirAll(r.nameDir(name), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(tf, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(r.nameDir(name), "tags.json"), b, 0o644)
}

// Interface conformance.
var _ Registry = (*FileRegistry)(nil)
