package ontology

import "gopkg.in/yaml.v3"

// This file carries the OAG schema kinds (elo_oag.md). OAG — Ontology-
// Augmented Generation — is the generative read surface of the ontology:
// typed objects are the retrieval unit, vector properties declare shape,
// embedding Functions own computation, and Retrievers are the declared,
// compiled, version-pinned packaging of a retrieval.

// Retriever is the declared retrieval surface (elo_oag.md §13). It packages
// an object query (§11) and a semantic retrieval (§12) under one name. The
// shape is fixed at `fab schema publish`; only the query text and k are bound
// parameters at call time (A7, X2).
type Retriever struct {
	Header `yaml:",inline"`
	Spec   RetrieverSpec `yaml:"spec"`
}

// RetrieverSpec is the body of one Retriever declaration.
type RetrieverSpec struct {
	Description string `yaml:"description,omitempty"`

	// Object-query surface (elo_oag.md §11) — the structured types and
	// accessible properties this retriever exposes. Projection is the
	// token-efficiency lever: the model sees only these properties.
	Objects    []RetrieverObject `yaml:"objects,omitempty"`
	Operations []string          `yaml:"operations,omitempty"` // filter | aggregate | inspect | traverse
	Traverse   []string          `yaml:"traverse,omitempty"`   // links the object query may follow

	// Semantic surface (elo_oag.md §12).
	QueryPreprocessing string            `yaml:"query_preprocessing,omitempty"` // none | extract | synonyms | hyde
	Retrieve           RetrieverRetrieve `yaml:"retrieve"`
	Hydrate            *RetrieverHydrate `yaml:"hydrate,omitempty"`
	Returns            *RetrieverReturns `yaml:"returns,omitempty"`
}

// RetrieverObject lists one object type and the accessible properties the
// retriever projects (elo_oag.md §11 — accessible-property projection).
type RetrieverObject struct {
	ObjectType string   `yaml:"object_type"`
	Properties []string `yaml:"properties,omitempty"`
}

// RetrieverRetrieve declares the semantic and lexical legs plus the fusion
// strategy (elo_oag.md §12 — hybrid retrieval).
type RetrieverRetrieve struct {
	Semantic *RetrieverLeg `yaml:"semantic,omitempty"`
	Lexical  *RetrieverLeg `yaml:"lexical,omitempty"`
	Fusion   string        `yaml:"fusion,omitempty"` // rrf | semantic_only | lexical_only
}

// RetrieverLeg is one retrieval leg: which property it runs over and how many
// candidates it returns before fusion.
type RetrieverLeg struct {
	Property string `yaml:"property"`
	K        int    `yaml:"k,omitempty"`
}

// RetrieverHydrate declares the post-fusion link traversal (search-around)
// used to pull related objects into context, depth-limited per
// elo_ontology.md §10.
type RetrieverHydrate struct {
	Traverse []string `yaml:"traverse,omitempty"`
	Depth    int      `yaml:"depth,omitempty"`
}

// RetrieverReturns projects the final property set handed to the model.
type RetrieverReturns struct {
	Properties []string `yaml:"properties,omitempty"`
}

// ChunkingSpec configures how an embedding Function splits source text before
// embedding (elo_oag.md §5). In YAML it is either the scalar "none" or a
// mapping {strategy, size, overlap}; the custom unmarshaller accepts both.
type ChunkingSpec struct {
	Strategy string `yaml:"strategy,omitempty"` // none | sentence | fixed
	Size     int    `yaml:"size,omitempty"`
	Overlap  int    `yaml:"overlap,omitempty"`
}

// UnmarshalYAML accepts `chunking: none` (scalar) as well as the full mapping
// form `chunking: { strategy: sentence, size: 256, overlap: 20 }`.
func (c *ChunkingSpec) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		c.Strategy = node.Value
		return nil
	}
	type plain ChunkingSpec
	var p plain
	if err := node.Decode(&p); err != nil {
		return err
	}
	*c = ChunkingSpec(p)
	return nil
}

// None reports whether chunking is disabled (unset or explicitly "none").
func (c *ChunkingSpec) None() bool {
	return c == nil || c.Strategy == "" || c.Strategy == "none"
}

// VectorProperties returns the vector-typed properties of an ObjectType
// (elo_oag.md §4). Used by the compiler to materialize the sidecar embedding
// table and by `fab oag doctor`.
func (o *ObjectType) VectorProperties() []Property {
	var out []Property
	for _, p := range o.Spec.Properties {
		if p.IsVector() {
			out = append(out, p)
		}
	}
	return out
}
