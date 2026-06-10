// Package ontology models the schema primitives described in
// .claude/plans/genesis/elo_ontology.md.
//
// The types here mirror the YAML kinds an FDE writes:
//
//   - ObjectType   — a business entity (one DB table per type, A3).
//   - LinkType     — a typed, directional relationship between ObjectTypes.
//   - Interface    — abstract polymorphism boundary.
//   - Aspect       — cross-layer extension that adds properties to a foreign type.
//   - ActionType   — named business operation with preconditions and side effects.
//   - AccessPolicy — type/row/property-level rules (Phase 5, ontology §17).
//   - Function     — derived-state computation declared in schema (elo_functions.md).
//   - Pipeline     — data ingestion declaration (elo_pipelines.md).
//
// These structs are the IR for the rest of the build pipeline (parser →
// snapshot → SQL/proto/OSDK generators).
package ontology

// Kind is the YAML kind discriminator. Always present so the parser routes
// correctly without inspecting the file path.
type Kind string

const (
	KindObjectType   Kind = "ObjectType"
	KindLinkType     Kind = "LinkType"
	KindInterface    Kind = "Interface"
	KindAspect       Kind = "Aspect"
	KindActionType   Kind = "ActionType"
	KindAccessPolicy Kind = "AccessPolicy"
	KindFunction     Kind = "Function"
	KindPipeline     Kind = "Pipeline"
	KindHook         Kind = "Hook"
	KindQuery        Kind = "Query"
	KindRetriever    Kind = "Retriever" // registered by meta-oag (elo_oag.md §14)
)

// Header is embedded by every YAML kind. apiVersion is always "fab/v1".
type Header struct {
	APIVersion string   `yaml:"apiVersion"`
	Kind       Kind     `yaml:"kind"`
	Metadata   Metadata `yaml:"metadata"`
}

// Metadata names the entity and tracks which layer owns it. Layer ownership is
// the foundation of the immutable contract rule (A5).
type Metadata struct {
	Name  string `yaml:"name"`
	Layer string `yaml:"layer,omitempty"`
}

// ObjectType is one business entity. See elo_ontology.md §4.
type ObjectType struct {
	Header `yaml:",inline"`
	Spec   ObjectTypeSpec `yaml:"spec"`
}

// ObjectTypeSpec carries the table-level configuration for one ObjectType.
// Implements declares interfaces this type satisfies (elo_ontology.md §5).
// Isolation enforces multi-tenant strictness (§17 isolation_key).
type ObjectTypeSpec struct {
	PrimaryKey  string           `yaml:"primaryKey"`
	Properties  []Property       `yaml:"properties"`
	Implements  []InterfaceRef   `yaml:"implements,omitempty"`
	Actions     []string         `yaml:"actions,omitempty"`
	Access      *AccessSpec      `yaml:"access,omitempty"`
	Isolation   *IsolationSpec   `yaml:"isolation,omitempty"`
	EditHistory *EditHistorySpec `yaml:"edit_history,omitempty"`
}

// Property is one column on an ObjectType.
//
// EditPolicy controls how user edits via Actions interact with pipeline
// re-syncs (elo_pipelines.md §5):
//
//   - user_wins      — user correction survives pipeline re-sync (default for free text)
//   - pipeline_wins  — pipeline always authoritative
//   - user_only      — pipeline never writes this property
//   - function_wins  — owned by a Function declared elsewhere in schema
//
// `fab schema validate` enforces that every function_wins property has exactly
// one Function claiming ownership (elo_functions.md §10).
type Property struct {
	Name       string   `yaml:"name"`
	Type       string   `yaml:"type"`
	Unique     bool     `yaml:"unique,omitempty"`
	Indexed    bool     `yaml:"indexed,omitempty"`
	Nullable   bool     `yaml:"nullable,omitempty"`
	Values     []string `yaml:"values,omitempty"` // enum values
	Items      string   `yaml:"items,omitempty"`  // array element type
	Visibility string   `yaml:"visibility,omitempty"`
	EditPolicy string   `yaml:"editPolicy,omitempty"`

	// Vector properties (elo_oag.md §4). A vector property declares shape
	// only — dimensions and index configuration. The model that fills it,
	// the source properties, and chunking live on an embedding Function
	// (elo_oag.md §5), never here.
	Dimensions int              `yaml:"dimensions,omitempty"`
	Index      *VectorIndexSpec `yaml:"index,omitempty"`
}

// IsVector reports whether this property is a vector property (elo_oag.md §4).
func (p Property) IsVector() bool { return p.Type == "vector" }

// VectorIndexSpec is the per-property ANN index configuration (elo_oag.md
// §10). This is storage configuration, not computation — it stays on the
// property the same way `indexed: true` does for scalars.
type VectorIndexSpec struct {
	Kind           string `yaml:"kind,omitempty"`            // hnsw (default)
	M              int    `yaml:"m,omitempty"`               // graph connectivity
	EfConstruction int    `yaml:"ef_construction,omitempty"` // build-time search width
	Metric         string `yaml:"metric,omitempty"`          // cosine | inner_product | l2
}

// InterfaceRef points to an Interface possibly defined in another layer.
type InterfaceRef struct {
	Layer     string `yaml:"layer,omitempty"`
	Interface string `yaml:"interface"`
}

// AccessSpec attaches an AccessPolicy reference to an ObjectType.
type AccessSpec struct {
	Default  string   `yaml:"default,omitempty"` // deny | allow
	Policies []string `yaml:"policies,omitempty"`
}

// IsolationSpec declares strict tenant isolation. With Enforce: strict the
// build refuses to compile a query that could cross tenants (§17).
type IsolationSpec struct {
	Key     string `yaml:"key"`
	Enforce string `yaml:"enforce,omitempty"` // strict | advisory
}

// EditHistorySpec configures retention for the per-property edit log (§14).
type EditHistorySpec struct {
	Retain string `yaml:"retain,omitempty"` // e.g. "365d"
}

// LinkType is a typed, directional, cardinality-constrained relationship.
//
// OnSourceDelete encodes cascade semantics (§16): restrict | cascade |
// set_null | detach.
type LinkType struct {
	Header `yaml:",inline"`
	Spec   LinkTypeSpec `yaml:"spec"`
}

// LinkTypeSpec carries the LinkType body.
type LinkTypeSpec struct {
	Source         TypeRef `yaml:"source"`
	Target         TypeRef `yaml:"target"`
	Cardinality    string  `yaml:"cardinality"` // one_to_one | one_to_many | many_to_many
	ReverseName    string  `yaml:"reverseName,omitempty"`
	OnSourceDelete string  `yaml:"on_source_delete,omitempty"`
}

// TypeRef points to an ObjectType potentially in another layer.
type TypeRef struct {
	Layer string `yaml:"layer"`
	Type  string `yaml:"type"`
}

// Interface is an abstract polymorphism boundary. ObjectTypes implement
// interfaces; aspects can attach to them.
type Interface struct {
	Header `yaml:",inline"`
	Spec   InterfaceSpec `yaml:"spec"`
}

// InterfaceSpec lists the properties any implementer must provide.
type InterfaceSpec struct {
	Properties []Property `yaml:"properties,omitempty"`
}

// Aspect adds properties to a foreign ObjectType without modifying it (P4).
type Aspect struct {
	Header `yaml:",inline"`
	Spec   AspectSpec `yaml:"spec"`
}

// AspectSpec records the parent type and the additive properties.
type AspectSpec struct {
	Extends    TypeRef    `yaml:"extends"`
	Properties []Property `yaml:"properties"`
}

// ActionType is a named business operation. Encodes intent — not CRUD.
type ActionType struct {
	Header `yaml:",inline"`
	Spec   ActionTypeSpec `yaml:"spec"`
}

// ActionTypeSpec carries the action contract: target, inputs, preconditions,
// writes, side effects.
type ActionTypeSpec struct {
	Target        string        `yaml:"target"`
	Inputs        []ActionInput `yaml:"inputs,omitempty"`
	Preconditions []string      `yaml:"preconditions,omitempty"` // expressions
	Writes        []string      `yaml:"writes,omitempty"`
	SideEffects   []SideEffect  `yaml:"sideEffects,omitempty"`
}

// ActionInput is one named parameter to an action.
type ActionInput struct {
	Name string `yaml:"name"`
	Type string `yaml:"type"`
}

// SideEffect is the declared intent of one downstream effect (webhook,
// audit log entry, notification). Implementation is dispatched by the
// runtime; the schema only carries declarations.
type SideEffect struct {
	Webhook string `yaml:"webhook,omitempty"`
	Audit   bool   `yaml:"audit,omitempty"`
	Notify  string `yaml:"notify,omitempty"`
}
