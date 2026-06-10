package pipeline

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// This file holds the two in-process sources: ontology (derived-object
// pipelines, elo_pipelines.md §6) and ai (model-generated rows, §4).

// Querier is the read surface a derived-object pipeline uses to query another
// ObjectType in the same ontology. The orchestrator binds the object store;
// derived pipelines run inside the ontology's permission model.
type Querier interface {
	Query(objectType string, filter map[string]any) ([]map[string]any, error)
}

// OntologySource reads rows from another ObjectType (derived pipelines).
type OntologySource struct {
	Querier    Querier
	ObjectType string
	Filter     map[string]any
}

// Fetch implements Source.
func (s OntologySource) Fetch(_ context.Context) ([]map[string]any, error) {
	return s.Querier.Query(s.ObjectType, s.Filter)
}

// AIClient is the model surface for ai sources — locally defined so the
// pipeline package stays decoupled; it matches internal/function.AIClient and
// the meta-ai adapter satisfies both.
type AIClient interface {
	Generate(ctx context.Context, model, prompt string) (string, error)
}

// AISource renders a prompt per trigger and parses the model response as JSON
// rows (array of objects, or one object).
type AISource struct {
	Client AIClient
	Model  string
	Prompt string
	// Vars substitutes {{key}} placeholders in Prompt — the trigger payload
	// for event-triggered pipelines.
	Vars map[string]any
}

var aiVarRe = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_.]*)\s*\}\}`)

// Fetch implements Source.
func (s AISource) Fetch(ctx context.Context) ([]map[string]any, error) {
	prompt := aiVarRe.ReplaceAllStringFunc(s.Prompt, func(m string) string {
		key := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(m, "{{"), "}}"))
		if v, ok := s.Vars[key]; ok {
			return fmt.Sprintf("%v", v)
		}
		return m
	})
	raw, err := s.Client.Generate(ctx, s.Model, prompt)
	if err != nil {
		return nil, fmt.Errorf("ai source: model call: %w", err)
	}
	rows, err := decodeWebhookBody([]byte(stripAIFences(raw)))
	if err != nil {
		return nil, fmt.Errorf("ai source: response is not JSON rows: %w", err)
	}
	return rows, nil
}

// stripAIFences removes a surrounding markdown code fence from a model reply.
func stripAIFences(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	s = strings.TrimPrefix(s, "```")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "```"))
}
