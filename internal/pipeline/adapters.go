package pipeline

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/fab-oss/foundry/internal/ontology"
)

// This file is the source-adapter registry from elo_pipelines.md §4. Source
// adapters follow the facade pattern from elo_adapters.md: the pipeline YAML
// declares the adapter type, the foundry binds the implementation, and
// missing providers fail with a structured, actionable error rather than a
// stack trace.

// AdapterNotInstalledError is the documented adapter-not-installed path: the
// adapter type is recognized, but no provider package implements its facade
// in this build.
type AdapterNotInstalledError struct {
	Adapter string // e.g. "kafka"
	Facade  string // the facade contract the provider must implement
	Hint    string // actionable next step
}

func (e *AdapterNotInstalledError) Error() string {
	return fmt.Sprintf("pipeline source adapter %q is not installed: no provider implements the %s facade in this build (elo_adapters.md). %s",
		e.Adapter, e.Facade, e.Hint)
}

// IsAdapterNotInstalled reports whether err is an AdapterNotInstalledError.
func IsAdapterNotInstalled(err error) bool {
	_, ok := err.(*AdapterNotInstalledError)
	return ok
}

// SourceConfig is everything a SourceFactory may need. The declaration fields
// come from the pipeline YAML; the binding fields (HTTP, Querier, AI,
// Database, Rows) are injected by the runtime that owns them. A factory whose
// binding is missing returns AdapterNotInstalledError.
type SourceConfig struct {
	Pipeline *ontology.Pipeline
	Source   ontology.PipelineSource
	// Settings carries adapter-level configuration from foundry.yaml's
	// pipeline-sources section (e.g. rest-api pagination keys).
	Settings map[string]any
	// BaseDir anchors relative paths for the file source.
	BaseDir string

	HTTP     *http.Client
	Querier  Querier
	AI       AIClient
	Database func(ctx context.Context, query string) ([]map[string]any, error)
	Rows     []map[string]any // slice source fixture
}

// setting returns Settings[key] as a string, or fallback.
func (c SourceConfig) setting(key, fallback string) string {
	if v, ok := c.Settings[key].(string); ok && v != "" {
		return v
	}
	return fallback
}

func (c SourceConfig) settingInt(key string, fallback int) int {
	switch v := c.Settings[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return fallback
}

// SourceFactory builds a Source from one pipeline's configuration.
type SourceFactory func(cfg SourceConfig) (Source, error)

// SourceRegistry maps adapter name → factory (facade pattern: providers
// register here; pipelines only name the adapter type).
type SourceRegistry struct {
	mu        sync.RWMutex
	factories map[string]SourceFactory
}

// NewSourceRegistry returns a registry pre-populated with every built-in
// source type from elo_pipelines.md §4. kafka/sqs/grpc/s3 are stub factories
// that return AdapterNotInstalledError until a provider package registers a
// real implementation over them.
func NewSourceRegistry() *SourceRegistry {
	r := &SourceRegistry{factories: map[string]SourceFactory{}}
	r.Register("slice", func(cfg SourceConfig) (Source, error) {
		return SliceSource{Rows: cfg.Rows}, nil
	})
	r.Register("database", newDatabaseSource)
	r.Register("rest-api", newRESTSource)
	r.Register("webhook", newWebhookSource)
	r.Register("ontology", newOntologySource)
	r.Register("ai", newAISource)
	r.Register("file", newFileSource)
	r.Register("kafka", notInstalled("kafka", "stream",
		`Install a kafka provider adapter and register it via Sources().Register("kafka", ...); for local development, buffer events with the "webhook" or "file" source.`))
	r.Register("sqs", notInstalled("sqs", "queue",
		`Install an sqs provider adapter and register it via Sources().Register("sqs", ...); for local development, buffer events with the "webhook" source.`))
	r.Register("grpc", notInstalled("grpc", "stream",
		`Install a grpc provider adapter and register it via Sources().Register("grpc", ...).`))
	r.Register("s3", notInstalled("s3", "storage",
		`Install an s3 provider adapter and register it via Sources().Register("s3", ...); the "file" source implements the same CSV/JSON ingestion contract for local development.`))
	return r
}

// Register binds factory to name, replacing any stub.
func (r *SourceRegistry) Register(name string, factory SourceFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.factories[name] = factory
}

// New builds the Source for adapter name.
func (r *SourceRegistry) New(name string, cfg SourceConfig) (Source, error) {
	r.mu.RLock()
	f, ok := r.factories[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("pipeline: unknown source adapter %q (known: %s)", name, strings.Join(r.Names(), ", "))
	}
	return f(cfg)
}

// Names returns the registered adapter names, sorted.
func (r *SourceRegistry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.factories))
	for n := range r.factories {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func notInstalled(adapter, facade, hint string) SourceFactory {
	return func(SourceConfig) (Source, error) {
		return nil, &AdapterNotInstalledError{Adapter: adapter, Facade: facade, Hint: hint}
	}
}

// DatabaseSource runs the pipeline's SQL query through an injected runner.
// The runner is bound by the orchestrator (typically pkg/adapter's database
// facade); standalone use without a binding is the not-installed path.
type DatabaseSource struct {
	Query  string
	Runner func(ctx context.Context, query string) ([]map[string]any, error)
}

// Fetch implements Source.
func (s DatabaseSource) Fetch(ctx context.Context) ([]map[string]any, error) {
	return s.Runner(ctx, s.Query)
}

func newDatabaseSource(cfg SourceConfig) (Source, error) {
	if cfg.Database == nil {
		return nil, &AdapterNotInstalledError{Adapter: "database", Facade: "database",
			Hint: "Bind a database facade implementation (pkg/adapter) to SourceConfig.Database; the worker assembly does this from foundry.yaml's pipeline-sources."}
	}
	return DatabaseSource{Query: cfg.Source.Query, Runner: cfg.Database}, nil
}

func newOntologySource(cfg SourceConfig) (Source, error) {
	if cfg.Querier == nil {
		return nil, &AdapterNotInstalledError{Adapter: "ontology", Facade: "ontology query",
			Hint: "Derived-object pipelines need a bound object store (SourceConfig.Querier); they run inside a worker assembly, not the standalone CLI."}
	}
	objectType := cfg.setting("object_type", cfg.Source.Connection)
	if objectType == "" {
		return nil, fmt.Errorf("pipeline: ontology source needs an object type (settings.object_type or source.connection)")
	}
	filter, _ := cfg.Settings["filter"].(map[string]any)
	return OntologySource{Querier: cfg.Querier, ObjectType: objectType, Filter: filter}, nil
}

func newAISource(cfg SourceConfig) (Source, error) {
	if cfg.AI == nil {
		return nil, &AdapterNotInstalledError{Adapter: "ai", Facade: "meta-ai model",
			Hint: "Bind an AIClient (the meta-ai adapter) to SourceConfig.AI; the worker assembly does this from foundry.yaml."}
	}
	if cfg.Source.Prompt == "" {
		return nil, fmt.Errorf("pipeline: ai source needs source.prompt")
	}
	vars, _ := cfg.Settings["vars"].(map[string]any)
	return AISource{Client: cfg.AI, Model: cfg.Source.Model, Prompt: cfg.Source.Prompt, Vars: vars}, nil
}
