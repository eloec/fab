package function

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/fab-oss/foundry/internal/ontology"
)

// This file implements AI functions from elo_functions.md §5: when
// implementation.adapter == "ai", the prompt template IS the implementation.
// The runtime renders the template from the trigger object's data, calls the
// model, and parses the JSON response into the declared output properties.
// The schema contract is identical to code functions — Run validates the
// returned dict against output.writes either way.

// AIClient is the model surface the AI adapter needs. The meta-ai adapter
// binds a real provider; tests use FakeAIClient.
type AIClient interface {
	Generate(ctx context.Context, model, prompt string) (string, error)
}

// placeholderRe matches {{segment.property}} with optional inner whitespace.
var placeholderRe = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)

// RenderPrompt substitutes {{object.property}} placeholders from the trigger
// object's data. The first segment may be the literal "object" or the
// lowercased object type ({{voyage.id}} for a Voyage trigger). Placeholders
// whose first segment matches but whose property is absent render empty;
// placeholders with a foreign first segment are left untouched.
func RenderPrompt(tmpl, objectType string, data map[string]any) string {
	subject := strings.ToLower(objectType)
	return placeholderRe.ReplaceAllStringFunc(tmpl, func(m string) string {
		groups := placeholderRe.FindStringSubmatch(m)
		seg, prop := groups[1], groups[2]
		if seg != "object" && seg != subject {
			return m
		}
		v, ok := data[prop]
		if !ok {
			return ""
		}
		return fmt.Sprintf("%v", v)
	})
}

// AIHandler implements Handler for adapter: ai function specs.
type AIHandler struct {
	Spec   *ontology.Function
	Client AIClient
}

// NewAIHandler builds the Handler for an AI function spec.
func NewAIHandler(spec *ontology.Function, client AIClient) (*AIHandler, error) {
	if spec == nil {
		return nil, fmt.Errorf("function: nil spec")
	}
	if spec.Spec.Implementation.Adapter != "ai" {
		return nil, fmt.Errorf("function %s: implementation.adapter is %q, want \"ai\"", spec.Metadata.Name, spec.Spec.Implementation.Adapter)
	}
	if spec.Spec.Implementation.Prompt == "" {
		return nil, fmt.Errorf("function %s: ai implementation has no prompt", spec.Metadata.Name)
	}
	if client == nil {
		return nil, fmt.Errorf("function %s: nil AIClient", spec.Metadata.Name)
	}
	return &AIHandler{Spec: spec, Client: client}, nil
}

// Execute fetches the trigger object through the scoped OSDK, renders the
// prompt, calls the model, and parses the response as a JSON object.
func (h *AIHandler) Execute(ctx context.Context, fctx FunctionContext, osdk ScopedOSDK) (map[string]any, error) {
	data := map[string]any{}
	if fctx.ObjectType != "" && fctx.ObjectID != "" && osdk != nil {
		row, err := osdk.Get(ctx, fctx.ObjectType, fctx.ObjectID)
		if err != nil {
			return nil, fmt.Errorf("ai function %s: read trigger object: %w", h.Spec.Metadata.Name, err)
		}
		data = row
	}
	prompt := RenderPrompt(h.Spec.Spec.Implementation.Prompt, fctx.ObjectType, data)
	raw, err := h.Client.Generate(ctx, h.Spec.Spec.Implementation.Model, prompt)
	if err != nil {
		return nil, fmt.Errorf("ai function %s: model call: %w", h.Spec.Metadata.Name, err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(stripFences(raw)), &out); err != nil {
		return nil, fmt.Errorf("ai function %s: response is not a JSON object: %w", h.Spec.Metadata.Name, err)
	}
	return out, nil
}

// RegisterAI binds spec to a model-backed Handler in the registry.
func RegisterAI(r *Registry, spec *ontology.Function, client AIClient) error {
	h, err := NewAIHandler(spec, client)
	if err != nil {
		return err
	}
	return r.Register(spec, h)
}

// stripFences removes a surrounding markdown code fence — models add them
// even when told "JSON only".
func stripFences(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	s = strings.TrimPrefix(s, "```")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:] // drop the language tag line
	}
	s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	return strings.TrimSpace(s)
}

// FakeAIClient is the deterministic AIClient for tests. Generate returns
// Response (or Err) and records every call.
type FakeAIClient struct {
	Response string
	Err      error

	mu    sync.Mutex
	calls []FakeAICall
}

// FakeAICall records one Generate invocation.
type FakeAICall struct {
	Model  string
	Prompt string
}

// Generate implements AIClient.
func (f *FakeAIClient) Generate(_ context.Context, model, prompt string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, FakeAICall{Model: model, Prompt: prompt})
	f.mu.Unlock()
	if f.Err != nil {
		return "", f.Err
	}
	return f.Response, nil
}

// Calls returns a copy of every recorded call.
func (f *FakeAIClient) Calls() []FakeAICall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeAICall(nil), f.calls...)
}
