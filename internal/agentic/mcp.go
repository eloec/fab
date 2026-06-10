// Package agentic implements the agent-facing surface from
// .claude/plans/genesis/elo_agentic.md.
//
// FAB's agentic-first design (A11) means every interface exposes structured
// state — declarations are the primary nav surface, not source code. This
// package contains:
//
//   - The MCP-style query API (§2). The transport (the actual MCP HTTP
//     server) is provider-specific; we expose the read-only state functions
//     so they can be served by any transport.
//   - JSON helpers for structured CLI output (§3). Built on internal/jsonout.
//   - CLAUDE.md scaffolding helpers (§5).
package agentic

import (
	"sort"

	"github.com/fab-oss/foundry/internal/foundry"
	"github.com/fab-oss/foundry/internal/layer"
	"github.com/fab-oss/foundry/internal/ontology"
)

// Server holds the in-process state the MCP transport reads from. The HTTP
// transport (cmd/fab-mcp) wires the same Server to JSON-RPC handlers, but
// the data accessors live here so they are testable without an HTTP server.
//
// Root is the foundry root directory — the file-backed queries (assemblies,
// build state, §2) read from it.
type Server struct {
	Root     string
	Manifest *foundry.Manifest
	Plan     *layer.Plan
	Snapshot *ontology.Snapshot
}

// OntologyTypes returns every ObjectType name across active layers.
//
// Mirrors `mcp: ontology.types()` from §2.
func (s *Server) OntologyTypes() []string {
	if s.Snapshot == nil {
		return nil
	}
	out := make([]string, 0, len(s.Snapshot.ObjectTypes))
	for _, t := range s.Snapshot.ObjectTypes {
		out = append(out, t.Metadata.Name)
	}
	sort.Strings(out)
	return out
}

// OntologyType returns the full schema for one type — properties, aspects
// extending it, links it participates in, and actions targeting it. Used by
// `mcp: ontology.type("Vessel")`.
type TypeView struct {
	Name       string              `json:"name"`
	Layer      string              `json:"layer"`
	Properties []ontology.Property `json:"properties"`
	Aspects    []string            `json:"aspects"`
	Links      []string            `json:"links"`
	Actions    []string            `json:"actions"`
}

// OntologyType returns the merged view of name, or nil if absent.
func (s *Server) OntologyType(name string) *TypeView {
	if s.Snapshot == nil {
		return nil
	}
	t := s.Snapshot.FindObjectType(name)
	if t == nil {
		return nil
	}
	v := &TypeView{
		Name:       t.Metadata.Name,
		Layer:      t.Metadata.Layer,
		Properties: t.Spec.Properties,
	}
	for _, a := range s.Snapshot.Aspects {
		if a.Spec.Extends.Type == name {
			v.Aspects = append(v.Aspects, a.Metadata.Name)
		}
	}
	for _, l := range s.Snapshot.LinkTypes {
		if l.Spec.Source.Type == name || l.Spec.Target.Type == name {
			v.Links = append(v.Links, l.Metadata.Name)
		}
	}
	for _, a := range s.Snapshot.ActionTypes {
		if a.Spec.Target == name {
			v.Actions = append(v.Actions, a.Metadata.Name)
		}
	}
	sort.Strings(v.Aspects)
	sort.Strings(v.Links)
	sort.Strings(v.Actions)
	return v
}

// OntologyProviders returns the layer that owns objectName plus every layer
// that contributes aspects to it. Used by `mcp: ontology.providers("Vessel")`.
func (s *Server) OntologyProviders(name string) []string {
	if s.Snapshot == nil {
		return nil
	}
	seen := map[string]bool{}
	if t := s.Snapshot.FindObjectType(name); t != nil {
		seen[t.Metadata.Layer] = true
	}
	for _, a := range s.Snapshot.Aspects {
		if a.Spec.Extends.Type == name {
			seen[a.Metadata.Layer] = true
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// LayersGraph returns the topological order of active layers. Used by
// `mcp: layers.graph()`.
func (s *Server) LayersGraph() []LayerNode {
	if s.Plan == nil {
		return nil
	}
	out := make([]LayerNode, 0, len(s.Plan.Order))
	for _, m := range s.Plan.Order {
		deps := make([]string, 0, len(m.Spec.DependsOn))
		for _, d := range m.Spec.DependsOn {
			deps = append(deps, d.Name)
		}
		sort.Strings(deps)
		out = append(out, LayerNode{
			Name:      m.Metadata.Name,
			Version:   m.Metadata.Version,
			Origin:    string(m.Metadata.Origin),
			DependsOn: deps,
		})
	}
	return out
}

// LayerNode is one entry in the layer graph response.
type LayerNode struct {
	Name      string   `json:"name"`
	Version   string   `json:"version"`
	Origin    string   `json:"origin,omitempty"`
	DependsOn []string `json:"depends_on,omitempty"`
}

// LayersDependents returns the layers that depend on layerName, transitively.
// Used by `mcp: layers.dependents("meta-core")` to answer "what breaks if
// I remove this layer".
func (s *Server) LayersDependents(layerName string) []string {
	if s.Plan == nil {
		return nil
	}
	seen := map[string]bool{}
	visit := func(name string) {} // forward-declare so the closure can recurse
	visit = func(name string) {
		for _, m := range s.Plan.Order {
			for _, d := range m.Spec.DependsOn {
				if d.Name == name && !seen[m.Metadata.Name] {
					seen[m.Metadata.Name] = true
					visit(m.Metadata.Name)
				}
			}
		}
	}
	visit(layerName)
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
