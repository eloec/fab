package ontology

// AccessPolicy is the schema-declared authorization surface (§17).
// Apps never write permission checks — the OSDK enforces these rules.
type AccessPolicy struct {
	Header `yaml:",inline"`
	Spec   AccessPolicySpec `yaml:"spec"`
}

// AccessPolicySpec lists Rules and ActionRules. Rules apply to read/write
// operations on the object_type; ActionRules gate specific Action invocations.
type AccessPolicySpec struct {
	ObjectType  string             `yaml:"object_type"`
	Rules       []AccessRule       `yaml:"rules,omitempty"`
	ActionRules []AccessActionRule `yaml:"action_rules,omitempty"`
}

// AccessRule is one entry in an AccessPolicy.
//
// RowFilter is a SQL-like predicate evaluated server-side; the OSDK compiles
// it into the WHERE clause for that role. ExcludeProperties strips columns
// before serialization.
type AccessRule struct {
	Role              string   `yaml:"role"`
	Operations        []string `yaml:"operations,omitempty"` // read | write
	RowFilter         string   `yaml:"row_filter,omitempty"`
	ExcludeProperties []string `yaml:"exclude_properties,omitempty"`
}

// AccessActionRule restricts who can invoke an Action and under what predicate.
type AccessActionRule struct {
	Action    string `yaml:"action"`
	Role      string `yaml:"role"`
	Condition string `yaml:"condition,omitempty"`
}

// Function is a derived-state computation declared in schema (elo_functions.md).
// Pure-compute: declared inputs, declared outputs, no side effects. Function
// writes carry editPolicy: function_wins.
type Function struct {
	Header `yaml:",inline"`
	Spec   FunctionSpec `yaml:"spec"`
}

// FunctionSpec mirrors elo_functions.md §2.
type FunctionSpec struct {
	Trigger        FunctionTrigger `yaml:"trigger"`
	Implementation FunctionImpl    `yaml:"implementation"`
	Input          FunctionIO      `yaml:"input"`
	Output         FunctionIO      `yaml:"output"`
}

// FunctionTrigger lists every condition under which the function fires. Any
// non-empty trigger fires the function (semantics: OR).
type FunctionTrigger struct {
	OnObjectUpdated   []TriggerObjectUpdate `yaml:"on_object_updated,omitempty"`
	OnActionCompleted []TriggerActionRef    `yaml:"on_action_completed,omitempty"`
	OnEvent           []TriggerEventRef     `yaml:"on_event,omitempty"`
	Schedule          string                `yaml:"schedule,omitempty"` // cron expr
	OnDemand          bool                  `yaml:"on_demand,omitempty"`
}

// TriggerObjectUpdate fires when the listed properties change on object_type.
type TriggerObjectUpdate struct {
	ObjectType string   `yaml:"object_type"`
	Properties []string `yaml:"properties,omitempty"`
}

// TriggerActionRef fires when a specific Action commits.
type TriggerActionRef struct {
	Layer  string `yaml:"layer"`
	Action string `yaml:"action"`
}

// TriggerEventRef fires on a domain event.
type TriggerEventRef struct {
	Layer string `yaml:"layer"`
	Event string `yaml:"event"`
}

// FunctionImpl describes how to run the function. One of:
//   - Language + Entrypoint — hand-written code
//   - Adapter: ai — AI function (elo_functions.md §5), Model + Prompt
//   - Adapter: embedding — embedding Function (elo_oag.md §5), Model + Chunking
type FunctionImpl struct {
	Adapter    string        `yaml:"adapter,omitempty"`
	Model      string        `yaml:"model,omitempty"`
	Prompt     string        `yaml:"prompt,omitempty"`
	Language   string        `yaml:"language,omitempty"`
	Entrypoint string        `yaml:"entrypoint,omitempty"`
	Chunking   *ChunkingSpec `yaml:"chunking,omitempty"` // embedding Functions only
}

// FunctionIO declares the typed inputs (reads) and outputs (writes).
// The runtime injects an OSDK scoped exactly to what reads enumerates.
type FunctionIO struct {
	Reads  []FunctionRead  `yaml:"reads,omitempty"`
	Writes []FunctionWrite `yaml:"writes,omitempty"`
}

// FunctionRead is one declared input — an object type plus optional link
// traversal (`via_link`) and property projection.
type FunctionRead struct {
	ObjectType string   `yaml:"object_type"`
	Properties []string `yaml:"properties,omitempty"`
	ViaLink    string   `yaml:"via_link,omitempty"`
}

// FunctionWrite is one declared output property. EditPolicy is recorded for
// schema-validation cross-checks.
type FunctionWrite struct {
	ObjectType string   `yaml:"object_type"`
	Property   string   `yaml:"property"`
	Type       string   `yaml:"type,omitempty"`
	EditPolicy string   `yaml:"editPolicy,omitempty"`
	Values     []string `yaml:"values,omitempty"` // for enum outputs
}

// Pipeline is the data-ingest primitive (elo_pipelines.md §2).
type Pipeline struct {
	Header `yaml:",inline"`
	Spec   PipelineSpec `yaml:"spec"`
}

// PipelineSpec is the body of one pipeline declaration.
type PipelineSpec struct {
	Trigger    PipelineTrigger `yaml:"trigger"`
	Source     PipelineSource  `yaml:"source"`
	Target     PipelineTarget  `yaml:"target"`
	Mode       string          `yaml:"mode,omitempty"`       // upsert | replace | append | delete-missing
	EditPolicy string          `yaml:"editPolicy,omitempty"` // respect | overwrite | function_wins
}

// PipelineTrigger mirrors the cron / event / streaming model from §3.
type PipelineTrigger struct {
	Schedule  string                `yaml:"schedule,omitempty"`
	OnEvent   []TriggerObjectUpdate `yaml:"on_event,omitempty"`
	Streaming *PipelineStreaming    `yaml:"streaming,omitempty"`
	OnDemand  bool                  `yaml:"on_demand,omitempty"`
}

// PipelineStreaming describes a long-running consumer with checkpoints.
type PipelineStreaming struct {
	Source        string `yaml:"source"`
	ConsumerGroup string `yaml:"consumer_group,omitempty"`
	Checkpoint    string `yaml:"checkpoint,omitempty"`
	Delivery      string `yaml:"delivery,omitempty"` // exactly_once | at_least_once
}

// PipelineSource selects the upstream system. Adapter is the source-adapter
// type from elo_pipelines.md §4 (database | rest-api | kafka | sqs | s3 | ai
// | webhook | ontology).
type PipelineSource struct {
	Adapter      string `yaml:"adapter"`
	Connection   string `yaml:"connection,omitempty"`
	Query        string `yaml:"query,omitempty"`
	Deserializer string `yaml:"deserializer,omitempty"`
	Model        string `yaml:"model,omitempty"`  // AI source
	Prompt       string `yaml:"prompt,omitempty"` // AI source
}

// PipelineTarget is the ObjectType written to. Mapping is property = expression.
type PipelineTarget struct {
	ObjectType string            `yaml:"objectType"`
	Mapping    map[string]string `yaml:"mapping,omitempty"`
}

// Hook intercepts an action or event (elo_hooks.md). Declared in schema/hooks/.
type Hook struct {
	Header `yaml:",inline"`
	Spec   HookSpec `yaml:"spec"`
}

// HookSpec carries the hook body. Type is one of:
//
//	pre-action | post-action | on-object-updated | on-event.
type HookSpec struct {
	Type           string         `yaml:"type"`
	Target         HookTarget     `yaml:"target"`
	Implementation FunctionImpl   `yaml:"implementation"`
	OnAbort        *HookAbortSpec `yaml:"on_abort,omitempty"`
}

// HookTarget binds a hook to an Action, ObjectType, or domain event.
type HookTarget struct {
	Layer      string   `yaml:"layer,omitempty"`
	Action     string   `yaml:"action,omitempty"`
	ObjectType string   `yaml:"object_type,omitempty"`
	Properties []string `yaml:"properties,omitempty"`
	Event      string   `yaml:"event,omitempty"`
}

// HookAbortSpec is the structured error returned to the caller when a
// pre-action hook aborts.
type HookAbortSpec struct {
	ErrorCode string `yaml:"error_code"`
	Message   string `yaml:"message"`
}

// Query is a pre-compiled named query (elo_osdk.md §4).
type Query struct {
	Header `yaml:",inline"`
	Spec   QuerySpec `yaml:"spec"`
}

// QuerySpec carries the parameters and SQL body for one query module entry.
type QuerySpec struct {
	Description    string       `yaml:"description,omitempty"`
	Parameters     []QueryParam `yaml:"parameters,omitempty"`
	Returns        QueryReturns `yaml:"returns"`
	Implementation QueryImpl    `yaml:"implementation"`
}

// QueryParam is one named parameter on a Query.
type QueryParam struct {
	Name    string `yaml:"name"`
	Type    string `yaml:"type"`
	Default any    `yaml:"default,omitempty"`
}

// QueryReturns describes the typed output rows.
type QueryReturns struct {
	ObjectType string   `yaml:"object_type"`
	Properties []string `yaml:"properties,omitempty"`
}

// QueryImpl is the body — currently SQL only. Multi-language bodies (e.g. an
// expression DSL) can be added later as new fields.
type QueryImpl struct {
	SQL string `yaml:"sql,omitempty"`
}
