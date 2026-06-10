// Package pipeline implements the data-ingest runtime described in
// .claude/plans/genesis/elo_pipelines.md.
//
// A pipeline declares a Source (database / kafka / rest-api / ai / ...), a
// Target object type, and a property mapping. The runtime fetches rows from
// the source, applies the mapping, and writes into the object store while
// honouring per-property edit policy from elo_ontology.md §14.
//
// This package contains:
//   - The Source interface, a registry of source adapters (elo_pipelines.md §4),
//     and in-memory implementations for tests.
//   - The Engine that runs one batch pass (modes: upsert | replace | append |
//     delete-missing, §2).
//   - Edit-policy merging via internal/ontology.MergeWithEdits with conflict
//     counting (§5, §8).
//   - The streaming Runner with checkpoints, exactly-once commit, dead-letter
//     queue, and backpressure (§7).
//   - The RunStore behind `fab pipeline status/show` (§8, §11).
package pipeline

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/fab-oss/foundry/internal/ontology"
)

// Source produces rows for one pipeline pass.
//
// Adapter interpretation (elo_pipelines.md §4):
//
//	database   — SQL query against the configured connection, returns rows
//	rest-api   — paginated GET, returns JSON objects flattened to map[string]any
//	kafka      — consume one batch from configured topic
//	sqs        — receive one batch from configured queue
//	s3         — read the configured prefix
//	ai         — call the AI adapter with the prompt; result is parsed JSON rows
//	ontology   — query another ObjectType (derived pipeline)
//	webhook    — read the webhook receiver's buffer
//	file       — local CSV/JSON ingestion (the dev stand-in for s3)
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

// ReadingSink is the optional surface the engine uses to diff source rows
// against current target state — it backs the Skipped counter ("no change",
// elo_pipelines.md §8) and append mode's existence check.
type ReadingSink interface {
	Lookup(ctx context.Context, objectType, id string) (map[string]any, bool, error)
}

// DeletingSink is the optional surface delete-missing mode needs: after the
// sync, target objects absent from the source batch are deleted.
type DeletingSink interface {
	Delete(ctx context.Context, objectType, id string) error
	IDs(ctx context.Context, objectType string) ([]string, error)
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

	objectType := p.Spec.Target.ObjectType
	mapped := make([]map[string]any, 0, len(rows))
	for _, src := range rows {
		row, err := applyMapping(p.Spec.Target.Mapping, src)
		if err != nil {
			res.Errors++
			continue
		}
		merged, conflicts := e.merge(ctx, objectType, row)
		res.Conflicts += conflicts
		mapped = append(mapped, merged)
	}

	mode := normaliseMode(p.Spec.Mode)
	switch mode {
	case "replace":
		if err := e.Sink.Replace(ctx, objectType, mapped); err != nil {
			return res, fmt.Errorf("sink replace: %w", err)
		}
		res.Upserted = len(mapped)

	case "append":
		// Append never touches existing rows: present rows count as skipped.
		reader, ok := e.Sink.(ReadingSink)
		if !ok {
			return res, fmt.Errorf("pipeline %s: append mode requires a sink with Lookup support", p.Metadata.Name)
		}
		for _, row := range mapped {
			if id := primaryKey(row); id != "" {
				if _, exists, err := reader.Lookup(ctx, objectType, id); err == nil && exists {
					res.Skipped++
					continue
				}
			}
			e.upsertOne(ctx, objectType, row, &res)
		}

	case "upsert", "delete-missing":
		reader, canRead := e.Sink.(ReadingSink)
		seen := map[string]bool{}
		for _, row := range mapped {
			id := primaryKey(row)
			if id != "" {
				seen[id] = true
			}
			if canRead && id != "" {
				if current, exists, err := reader.Lookup(ctx, objectType, id); err == nil && exists && reflect.DeepEqual(current, row) {
					res.Skipped++ // no change vs target — §8 "skipped"
					continue
				}
			}
			e.upsertOne(ctx, objectType, row, &res)
		}
		if mode == "delete-missing" {
			deleter, ok := e.Sink.(DeletingSink)
			if !ok {
				return res, fmt.Errorf("pipeline %s: delete-missing mode requires a sink with Delete/IDs support", p.Metadata.Name)
			}
			ids, err := deleter.IDs(ctx, objectType)
			if err != nil {
				return res, fmt.Errorf("sink ids: %w", err)
			}
			for _, id := range ids {
				if seen[id] {
					continue
				}
				if err := deleter.Delete(ctx, objectType, id); err != nil {
					res.Errors++
					continue
				}
				res.Deleted++
			}
		}

	default:
		return res, fmt.Errorf("pipeline %s: unknown mode %q (want upsert | replace | append | delete-missing)", p.Metadata.Name, mode)
	}
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}

func (e Engine) upsertOne(ctx context.Context, objectType string, row map[string]any, res *Result) {
	if err := e.Sink.Upsert(ctx, objectType, row); err != nil {
		res.Errors++
		return
	}
	res.Upserted++
}

// merge overlays edit-store entries on top of the source row using the
// per-property edit policy. The second return value counts conflicts: cases
// where the source value differed from a winning edit and the edit was kept
// (elo_pipelines.md §8 — "conflicts: edit policy applied").
func (e Engine) merge(ctx context.Context, objectType string, src map[string]any) (map[string]any, int) {
	if e.EditPolicyForProperty == nil || e.EditsForObject == nil {
		return src, 0
	}
	id := primaryKey(src)
	if id == "" {
		return src, 0
	}
	edits, err := e.EditsForObject(ctx, objectType, id)
	if err != nil {
		return src, 0
	}
	conflicts := 0
	for _, ed := range edits {
		switch e.EditPolicyForProperty(objectType, ed.Property) {
		case ontology.EditPolicyUserWins, ontology.EditPolicyUserOnly, ontology.EditPolicyFunctionWins:
			if base, present := src[ed.Property]; present && !reflect.DeepEqual(base, ed.Value) {
				conflicts++
			}
		}
	}
	merged := ontology.MergeWithEdits(src, edits, func(p string) ontology.EditPolicy {
		return e.EditPolicyForProperty(objectType, p)
	})
	return merged, conflicts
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

// Result captures the outcome of one pipeline pass, structured for OTEL
// export and for the --json envelope of `fab pipeline run/show`.
type Result struct {
	Pipeline   string    `json:"pipeline"`
	StartedAt  time.Time `json:"started_at"`
	DurationMS int64     `json:"duration_ms"`
	Fetched    int       `json:"fetched"`
	Upserted   int       `json:"upserted"`
	Skipped    int       `json:"skipped"`
	Conflicts  int       `json:"conflicts"`
	Deleted    int       `json:"deleted"`
	Errors     int       `json:"errors"`
}
