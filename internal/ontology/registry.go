package ontology

import (
	"context"
	"errors"
	"sync"
)

// Registry is the metadata-plane store described in elo_ontology.md §6: it
// holds versioned, immutable snapshots and named tags pointing to one
// snapshot version per environment.
//
// We expose Registry as an interface so the production implementation
// (PostgreSQL via Atlas migrations) is one of several. MemoryRegistry below is
// the test/dev implementation that ships with the CLI for local snapshots.
type Registry interface {
	Publish(ctx context.Context, snap *Snapshot) error
	GetVersion(ctx context.Context, name, version string) (*Snapshot, error)
	Resolve(ctx context.Context, name, tag string) (*Snapshot, error)
	Tag(ctx context.Context, name, tag, version string) error
	List(ctx context.Context, name string) ([]*Snapshot, error)
}

// ErrNotFound is returned when a Registry call cannot find the requested entry.
var ErrNotFound = errors.New("ontology: not found")

// MemoryRegistry is the in-process Registry used by tests and `fab schema
// publish` against a local cache. It is concurrency-safe so the MCP server
// (elo_agentic.md §2) can read while a publish is in flight.
type MemoryRegistry struct {
	mu        sync.RWMutex
	snapshots map[string]map[string]*Snapshot // name → version → Snapshot
	tags      map[string]map[string]string    // name → tag → version
}

// NewMemoryRegistry returns an empty MemoryRegistry.
func NewMemoryRegistry() *MemoryRegistry {
	return &MemoryRegistry{
		snapshots: map[string]map[string]*Snapshot{},
		tags:      map[string]map[string]string{},
	}
}

// Publish stores snap. Republishing the same (name, version) is a no-op when
// the digest matches; an error otherwise (immutability — elo_ontology.md §8).
func (r *MemoryRegistry) Publish(ctx context.Context, snap *Snapshot) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	versions, ok := r.snapshots[snap.Name]
	if !ok {
		versions = map[string]*Snapshot{}
		r.snapshots[snap.Name] = versions
	}
	if existing, ok := versions[snap.Version]; ok {
		if existing.Digest() != snap.Digest() {
			return errors.New("registry: snapshot is immutable; republish would change content digest")
		}
		return nil
	}
	versions[snap.Version] = snap
	return nil
}

// GetVersion returns the snapshot pinned at (name, version).
func (r *MemoryRegistry) GetVersion(ctx context.Context, name, version string) (*Snapshot, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if v, ok := r.snapshots[name][version]; ok {
		return v, nil
	}
	return nil, ErrNotFound
}

// Resolve follows a tag to its current version then returns the snapshot.
func (r *MemoryRegistry) Resolve(ctx context.Context, name, tag string) (*Snapshot, error) {
	r.mu.RLock()
	tags, ok := r.tags[name]
	if !ok {
		r.mu.RUnlock()
		return nil, ErrNotFound
	}
	version, ok := tags[tag]
	r.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	return r.GetVersion(ctx, name, version)
}

// Tag points a tag at an existing version. Tagging is the promotion mechanism
// in elo_ontology.md §8 — `fab schema promote staging prod`.
func (r *MemoryRegistry) Tag(ctx context.Context, name, tag, version string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.snapshots[name][version]; !ok {
		return ErrNotFound
	}
	tags, ok := r.tags[name]
	if !ok {
		tags = map[string]string{}
		r.tags[name] = tags
	}
	tags[tag] = version
	return nil
}

// List returns every published snapshot for one ontology name (any version).
func (r *MemoryRegistry) List(ctx context.Context, name string) ([]*Snapshot, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	versions, ok := r.snapshots[name]
	if !ok {
		return nil, nil
	}
	out := make([]*Snapshot, 0, len(versions))
	for _, v := range versions {
		out = append(out, v)
	}
	return out, nil
}
