// Package pipeline implements the data-ingest runtime described in
// .claude/plans/genesis/elo_pipelines.md.
//
// A pipeline declares a Source (database / kafka / rest-api / ai / ...), a
// Target object type, and a property mapping. The runtime fetches rows from
// the source, applies the mapping, and upserts into the object store while
// honouring per-property edit policy from elo_ontology.md §14.
//
// This package contains:
//   - The Source interface and a couple of in-memory implementations for tests.
//   - The Engine that runs one pipeline pass.
//   - Edit-policy merging via internal/ontology.MergeWithEdits.
//
// The hot-path runtime (streaming consumers with checkpoints, OTEL
// instrumentation) belongs to the production deployment. Here we keep a
// single-pass Engine that callers can wire to a cron loop or invoke from the
// `fab pipeline run` CLI.
package pipeline

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/fab-oss/foundry/internal/ontology"
)

// Source produces rows for one pipeline pass.
//
// Mode interpretation (elo_pipelines.md §4):
//
//   database   — SQL query against the configured connection, returns rows
//   rest-api   — paginated GET, returns JSON objects flattened to map[string]any
//   kafka      — consume one batch from configured topic
//   sqs        — receive one batch from configured queue
//   s3         — read the configured prefix
//   ai         — call the AI adapter with the prompt; result is one row
//   ontology   — query another ObjectType (derived pipeline)
//   webhook    — read the webhook receiver's queue
//
// The Source interface is a single Fetch — the engine takes care of the rest.
type Source interface {
	Fetch(ctx context.Context) ([]map[string]any, error)
}

// Sink writes merged rows to the target ObjectType. The runtime injects a
// concrete Sink (typically the OSDK runtime) so the engine remains decoupled
// from the storage layer.
type Sink interface {
	Upsert(ctx context.Context, objectType string, row map[string]any) error
	Replace(ctx context.Context, objectType string, rows []map[string]any) error
}

// Engine runs one pass of one pipeline.
type Engine struct {
	Source Source
	Sink   Sink
	// EditPolicyForProperty returns the policy for (objectType, propertyName).
	// Used to honour user_wins/pipeline_wins/function_wins/user_only at write
	// time. The pipeline runtime resolves this from the ontology snapshot.
	EditPolicyForProperty func(objectType, property string) ontology.EditPolicy
	// EditsForObject returns prior user/function edits for one row, keyed by
	// the source's primary key. The merger overlays these on the source row.
	EditsForObject func(ctx context.Context, objectType, id string) ([]ontology.EditEntry, error)
}

// Run executes one pass of p, returning a Result for observability.
//
// elo_pipelines.md §8 mandates that every pipeline run emits a structured
// record (records fetched / upserted / skipped / conflicts / errors). Result
// is what the OTEL exporter consumes; Engine emits it whether the caller is
// the CLI, a cron worker, or an integration test.
func (e Engine) Run(ctx context.Context, p *ontology.Pipeline) (Result, error) {
	if p == nil {
		return Result{}, fmt.Errorf("pipeline: nil pipeline")
	}
	if e.Source == nil || e.Sink == nil {
		return Result{}, fmt.Errorf("pipeline: source and sink are required")
	}
	start := time.Now()
	rows, err := e.Source.Fetch(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("source fetch: %w", err)
	}
	res := Result{
		Pipeline:  p.Metadata.Name,
		StartedAt: start,
		Fetched:   len(rows),
	}

	mapped := make([]map[string]any, 0, len(rows))
	for _, src := range rows {
		row, err := applyMapping(p.Spec.Target.Mapping, src)
		if err != nil {
			res.Errors++
			continue
		}
		merged := e.merge(ctx, p.Spec.Target.ObjectType, row)
		mapped = append(mapped, merged)
	}

	switch normaliseMode(p.Spec.Mode) {
	case "replace":
		if err := e.Sink.Replace(ctx, p.Spec.Target.ObjectType, mapped); err != nil {
			return res, fmt.Errorf("sink replace: %w", err)
		}
		res.Upserted = len(mapped)
	default:
		// upsert is the default per elo_pipelines.md §2.
		for _, row := range mapped {
			if err := e.Sink.Upsert(ctx, p.Spec.Target.ObjectType, row); err != nil {
				res.Errors++
				continue
			}
			res.Upserted++
		}
	}
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}

// merge overlays edit-store entries on top of the source row using the
// per-property edit policy.
func (e Engine) merge(ctx context.Context, objectType string, src map[string]any) map[string]any {
	if e.EditPolicyForProperty == nil || e.EditsForObject == nil {
		return src
	}
	id := primaryKey(src)
	if id == "" {
		return src
	}
	edits, err := e.EditsForObject(ctx, objectType, id)
	if err != nil {
		return src
	}
	return ontology.MergeWithEdits(src, edits, func(p string) ontology.EditPolicy {
		return e.EditPolicyForProperty(objectType, p)
	})
}

// applyMapping resolves the property = "source.<key>" expressions from the
// pipeline target's Mapping into a row keyed by target property names.
//
// Mapping values that don't start with "source." are treated as literals so
// authors can hardcode constants (e.g. tier: "free").
func applyMapping(mapping map[string]string, src map[string]any) (map[string]any, error) {
	if len(mapping) == 0 {
		// Identity mapping if none declared.
		out := make(map[string]any, len(src))
		for k, v := range src {
			out[k] = v
		}
		return out, nil
	}
	out := make(map[string]any, len(mapping))
	for target, expr := range mapping {
		if v, ok := strings.CutPrefix(expr, "source."); ok {
			out[target] = src[v]
			continue
		}
		out[target] = expr
	}
	return out, nil
}

// primaryKey returns row["id"] as a string, or "" if absent. The pipeline
// runtime needs a stable key to look up edit-store rows; "id" is the
// canonical primary key per elo_ontology.md §2.
func primaryKey(row map[string]any) string {
	if v, ok := row["id"].(string); ok {
		return v
	}
	return ""
}

func normaliseMode(s string) string {
	if s == "" {
		return "upsert"
	}
	return s
}

// Result captures the outcome of one pipeline pass, structured for OTEL export.
type Result struct {
	Pipeline   string
	StartedAt  time.Time
	DurationMS int64
	Fetched    int
	Upserted   int
	Skipped    int
	Conflicts  int
	Errors     int
}
