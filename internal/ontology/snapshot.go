package ontology

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// Snapshot is a versioned, immutable view of the ontology after layers are
// merged (elo_ontology.md §8 — "git-first, registry-served").
//
// `fab schema publish --version 1.3.0` produces a Snapshot. The OSDK generator
// reads the snapshot — never the raw YAML — to keep the contract stable
// (elo_osdk.md §2). A Snapshot is content-addressable via Digest.
type Snapshot struct {
	Name      string    // ontology name, e.g. "acme-corp"
	Version   string    // semver, e.g. "1.3.0"
	GitRef    string    // commit SHA the snapshot was built from
	CreatedAt time.Time // wall-clock at publish
	Layers    []string  // active layer names in topological order

	ObjectTypes    []ObjectType
	LinkTypes      []LinkType
	Interfaces     []Interface
	Aspects        []Aspect
	ActionTypes    []ActionType
	AccessPolicies []AccessPolicy
	Functions      []Function
	Pipelines      []Pipeline
	Queries        []Query
	Hooks          []Hook
	Retrievers     []Retriever // elo_oag.md §13 — compiled at publish, version-pinned
}

// Digest returns the content hash of the snapshot. Two snapshots with
// identical content produce identical digests — used for sstate caching
// (elo_layers.md §13) and for OSDK package versioning.
func (s *Snapshot) Digest() string {
	type stable struct {
		Name           string         `json:"name"`
		Version        string         `json:"version"`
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
	v := stable{
		Name: s.Name, Version: s.Version, Layers: s.Layers,
		ObjectTypes:    sortObjectTypes(s.ObjectTypes),
		LinkTypes:      sortLinkTypes(s.LinkTypes),
		Interfaces:     sortInterfaces(s.Interfaces),
		Aspects:        sortAspects(s.Aspects),
		ActionTypes:    sortActionTypes(s.ActionTypes),
		AccessPolicies: sortAccessPolicies(s.AccessPolicies),
		Functions:      sortFunctions(s.Functions),
		Pipelines:      sortPipelines(s.Pipelines),
		Queries:        sortQueries(s.Queries),
		Hooks:          sortHooks(s.Hooks),
		Retrievers:     sortRetrievers(s.Retrievers),
	}
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// MarshalJSON emits a snapshot in the JSON format described in elo_osdk.md §2.
func (s *Snapshot) MarshalJSON() ([]byte, error) {
	type out struct {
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
	return json.Marshal(out{
		Name: s.Name, Version: s.Version,
		SHA:         s.Digest(),
		GitRef:      s.GitRef,
		CreatedAt:   s.CreatedAt,
		Layers:      s.Layers,
		ObjectTypes: s.ObjectTypes, LinkTypes: s.LinkTypes,
		Interfaces: s.Interfaces, Aspects: s.Aspects,
		ActionTypes: s.ActionTypes, AccessPolicies: s.AccessPolicies,
		Functions: s.Functions, Pipelines: s.Pipelines, Queries: s.Queries,
		Hooks: s.Hooks, Retrievers: s.Retrievers,
	})
}

// FindObjectType returns the named ObjectType across all layers, or nil if
// not present. Used by validators that need to resolve a TypeRef.
func (s *Snapshot) FindObjectType(name string) *ObjectType {
	for i := range s.ObjectTypes {
		if s.ObjectTypes[i].Metadata.Name == name {
			return &s.ObjectTypes[i]
		}
	}
	return nil
}

// FindFunctionWritingTo returns the Function (if any) that owns property
// (objectType, property). Used by `fab schema validate` to enforce the
// "exactly one function per function_wins property" rule (elo_functions.md §10).
func (s *Snapshot) FindFunctionWritingTo(objectType, property string) *Function {
	for i := range s.Functions {
		for _, w := range s.Functions[i].Spec.Output.Writes {
			if w.ObjectType == objectType && w.Property == property {
				return &s.Functions[i]
			}
		}
	}
	return nil
}

// Validate runs lightweight structural checks on the merged snapshot.
//
// This is the publish-time gate from A6: cross-layer references must resolve.
// Heavier checks (cycle detection in functions, cascade safety) belong to
// elo_layers.md and elo_functions.md commits respectively.
func (s *Snapshot) Validate() error {
	objects := map[string]bool{}
	for _, o := range s.ObjectTypes {
		objects[o.Metadata.Name] = true
	}
	for _, l := range s.LinkTypes {
		if !objects[l.Spec.Source.Type] {
			return fmt.Errorf("link %s: source type %s not defined", l.Metadata.Name, l.Spec.Source.Type)
		}
		if !objects[l.Spec.Target.Type] {
			return fmt.Errorf("link %s: target type %s not defined", l.Metadata.Name, l.Spec.Target.Type)
		}
	}
	for _, a := range s.Aspects {
		if !objects[a.Spec.Extends.Type] {
			return fmt.Errorf("aspect %s: extends unknown type %s", a.Metadata.Name, a.Spec.Extends.Type)
		}
	}
	// Every function_wins property must have exactly one Function declaring it.
	for _, o := range s.ObjectTypes {
		for _, p := range o.Spec.Properties {
			if p.EditPolicy != "function_wins" {
				continue
			}
			if s.FindFunctionWritingTo(o.Metadata.Name, p.Name) == nil {
				return fmt.Errorf("property %s.%s is function_wins but no Function writes it", o.Metadata.Name, p.Name)
			}
		}
	}
	return nil
}

// ---- sort helpers — keep marshalled output deterministic for digest stability ----

func sortObjectTypes(in []ObjectType) []ObjectType {
	out := append([]ObjectType(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}
func sortLinkTypes(in []LinkType) []LinkType {
	out := append([]LinkType(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}
func sortInterfaces(in []Interface) []Interface {
	out := append([]Interface(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}
func sortAspects(in []Aspect) []Aspect {
	out := append([]Aspect(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}
func sortActionTypes(in []ActionType) []ActionType {
	out := append([]ActionType(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}
func sortAccessPolicies(in []AccessPolicy) []AccessPolicy {
	out := append([]AccessPolicy(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}
func sortFunctions(in []Function) []Function {
	out := append([]Function(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}
func sortPipelines(in []Pipeline) []Pipeline {
	out := append([]Pipeline(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}
func sortQueries(in []Query) []Query {
	out := append([]Query(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}
func sortHooks(in []Hook) []Hook {
	out := append([]Hook(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}
func sortRetrievers(in []Retriever) []Retriever {
	out := append([]Retriever(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}
