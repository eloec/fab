package layer

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/fab-oss/foundry/internal/ontology"
)

// Composer turns a resolved Plan into an ontology.Snapshot by merging each
// layer's schema/ directory in topological order.
//
// This is the implementation of elo_layers.md §7 — schema merging:
// dependencies are processed first, then the dependants' aspects layer on
// top. Cross-layer references resolve at this point; if a reference is broken
// (A6) Snapshot.Validate returns the error.
type Composer struct {
	Root string
}

// Compose runs Resolve then loads each layer's schema/ contents.
func (c Composer) Compose(name, version string) (*ontology.Snapshot, error) {
	plan, err := Resolver{Root: c.Root}.Resolve()
	if err != nil {
		return nil, err
	}
	return c.ComposePlan(plan, name, version)
}

// ComposePlan composes a snapshot from a pre-built plan.
//
// A layer.yaml without a schema/ directory contributes only metadata (e.g. an
// adapter-only or task-only layer). The composer skips it gracefully.
func (c Composer) ComposePlan(plan *Plan, name, version string) (*ontology.Snapshot, error) {
	snap := &ontology.Snapshot{
		Name: name, Version: version, CreatedAt: time.Now().UTC(),
	}
	for _, m := range plan.Order {
		snap.Layers = append(snap.Layers, m.Metadata.Name)
		schemaDir := filepath.Join(c.Root, "layers", m.Metadata.Name, "schema")
		// Resolve symlink so we read into the cached upstream layer if present.
		if real, err := filepath.EvalSymlinks(filepath.Dir(schemaDir)); err == nil {
			schemaDir = filepath.Join(real, "schema")
		}
		if _, err := os.Stat(schemaDir); err != nil {
			continue // adapter-only or task-only layer
		}
		merge, err := ontology.LoadDir(schemaDir)
		if err != nil {
			return nil, fmt.Errorf("layer %s: %w", m.Metadata.Name, err)
		}
		appendLayer(snap, m.Metadata.Name, merge)
	}
	if err := snap.Validate(); err != nil {
		return nil, err
	}
	return snap, nil
}

// appendLayer adds one layer's contributions to the snapshot, stamping the
// owning layer onto every entity for downstream code generators.
func appendLayer(snap *ontology.Snapshot, layerName string, l *ontology.Layer) {
	for i := range l.ObjectTypes {
		stampLayer(&l.ObjectTypes[i].Header, layerName)
		snap.ObjectTypes = append(snap.ObjectTypes, l.ObjectTypes[i])
	}
	for i := range l.LinkTypes {
		stampLayer(&l.LinkTypes[i].Header, layerName)
		snap.LinkTypes = append(snap.LinkTypes, l.LinkTypes[i])
	}
	for i := range l.Interfaces {
		stampLayer(&l.Interfaces[i].Header, layerName)
		snap.Interfaces = append(snap.Interfaces, l.Interfaces[i])
	}
	for i := range l.Aspects {
		stampLayer(&l.Aspects[i].Header, layerName)
		snap.Aspects = append(snap.Aspects, l.Aspects[i])
	}
	for i := range l.ActionTypes {
		stampLayer(&l.ActionTypes[i].Header, layerName)
		snap.ActionTypes = append(snap.ActionTypes, l.ActionTypes[i])
	}
	for i := range l.AccessPolicies {
		stampLayer(&l.AccessPolicies[i].Header, layerName)
		snap.AccessPolicies = append(snap.AccessPolicies, l.AccessPolicies[i])
	}
	for i := range l.Functions {
		stampLayer(&l.Functions[i].Header, layerName)
		snap.Functions = append(snap.Functions, l.Functions[i])
	}
	for i := range l.Pipelines {
		stampLayer(&l.Pipelines[i].Header, layerName)
		snap.Pipelines = append(snap.Pipelines, l.Pipelines[i])
	}
	for i := range l.Queries {
		stampLayer(&l.Queries[i].Header, layerName)
		snap.Queries = append(snap.Queries, l.Queries[i])
	}
	for i := range l.Hooks {
		stampLayer(&l.Hooks[i].Header, layerName)
		snap.Hooks = append(snap.Hooks, l.Hooks[i])
	}
	for i := range l.Retrievers {
		stampLayer(&l.Retrievers[i].Header, layerName)
		snap.Retrievers = append(snap.Retrievers, l.Retrievers[i])
	}
}

func stampLayer(h *ontology.Header, layerName string) {
	if h.Metadata.Layer == "" {
		h.Metadata.Layer = layerName
	}
}
