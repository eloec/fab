package function_test

import (
	"context"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/function"
	"github.com/fab-oss/foundry/internal/ontology"
)

func aiSpec() ontology.Function {
	return ontology.Function{
		Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindFunction, Metadata: ontology.Metadata{Name: "classify_voyage_anomaly"}},
		Spec: ontology.FunctionSpec{
			Trigger: ontology.FunctionTrigger{
				OnObjectUpdated: []ontology.TriggerObjectUpdate{{ObjectType: "Voyage", Properties: []string{"duration_hours"}}},
			},
			Implementation: ontology.FunctionImpl{
				Adapter: "ai",
				Model:   "claude-haiku-4-5-20251001",
				Prompt:  "Voyage {{voyage.id}}: {{voyage.origin}} -> {{voyage.destination}} took {{object.duration_hours}}h. JSON only.",
			},
			Input: ontology.FunctionIO{Reads: []ontology.FunctionRead{
				{ObjectType: "Voyage", Properties: []string{"id", "origin", "destination", "duration_hours"}},
			}},
			Output: ontology.FunctionIO{Writes: []ontology.FunctionWrite{
				{ObjectType: "Voyage", Property: "anomaly", Type: "boolean", EditPolicy: "function_wins"},
				{ObjectType: "Voyage", Property: "reason", Type: "string", EditPolicy: "function_wins"},
			}},
		},
	}
}

func TestRenderPrompt(t *testing.T) {
	data := map[string]any{"id": "vy-1", "origin": "Jebel Ali", "duration_hours": 90}
	cases := []struct {
		name, tmpl, want string
	}{
		{"lowercased type segment", "Voyage {{voyage.id}} from {{voyage.origin}}", "Voyage vy-1 from Jebel Ali"},
		{"object segment", "took {{object.duration_hours}}h", "took 90h"},
		{"missing property renders empty", "dest: {{voyage.destination}}.", "dest: ."},
		{"foreign segment untouched", "see {{port.name}}", "see {{port.name}}"},
		{"whitespace tolerated", "{{ voyage.id }}", "vy-1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := function.RenderPrompt(c.tmpl, "Voyage", data); got != c.want {
				t.Errorf("RenderPrompt = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAIFunctionHappyPath(t *testing.T) {
	spec := aiSpec()
	client := &function.FakeAIClient{Response: `{"anomaly": true, "reason": "ais gap"}`}
	h, err := function.NewAIHandler(&spec, client)
	if err != nil {
		t.Fatal(err)
	}
	inner := &memOSDK{objects: map[string]map[string]map[string]any{
		"Voyage": {"vy-1": {"id": "vy-1", "origin": "Jebel Ali", "destination": "Rotterdam", "duration_hours": 90}},
	}}
	fctx := function.FunctionContext{ObjectID: "vy-1", ObjectType: "Voyage", Trigger: "on_object_updated"}
	out, err := function.Run(context.Background(), &spec, h, fctx, function.NewScopedOSDK(&spec, inner))
	if err != nil {
		t.Fatal(err)
	}
	if out["anomaly"] != true || out["reason"] != "ais gap" {
		t.Errorf("output: %v", out)
	}
	calls := client.Calls()
	if len(calls) != 1 {
		t.Fatalf("calls: %d", len(calls))
	}
	if calls[0].Model != "claude-haiku-4-5-20251001" {
		t.Errorf("model: %q", calls[0].Model)
	}
	wantPrompt := "Voyage vy-1: Jebel Ali -> Rotterdam took 90h. JSON only."
	if calls[0].Prompt != wantPrompt {
		t.Errorf("prompt = %q, want %q", calls[0].Prompt, wantPrompt)
	}
}

func TestAIFunctionToleratesMarkdownFences(t *testing.T) {
	spec := aiSpec()
	client := &function.FakeAIClient{Response: "```json\n{\"anomaly\": false, \"reason\": \"normal\"}\n```"}
	h, err := function.NewAIHandler(&spec, client)
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.Execute(context.Background(), function.FunctionContext{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out["anomaly"] != false {
		t.Errorf("output: %v", out)
	}
}

func TestAIFunctionBadJSONFails(t *testing.T) {
	spec := aiSpec()
	client := &function.FakeAIClient{Response: "the voyage looks anomalous to me"}
	h, err := function.NewAIHandler(&spec, client)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.Execute(context.Background(), function.FunctionContext{}, nil)
	if err == nil {
		t.Fatal("expected error for non-JSON response")
	}
	if !strings.Contains(err.Error(), "not a JSON object") {
		t.Errorf("error: %v", err)
	}
}

func TestAIFunctionUndeclaredOutputKeyRejectedByRun(t *testing.T) {
	spec := aiSpec()
	client := &function.FakeAIClient{Response: `{"anomaly": true, "confidence": 0.9}`}
	h, err := function.NewAIHandler(&spec, client)
	if err != nil {
		t.Fatal(err)
	}
	_, err = function.Run(context.Background(), &spec, h, function.FunctionContext{}, nil)
	if err == nil || !strings.Contains(err.Error(), "undeclared output key") {
		t.Errorf("want undeclared-output error, got %v", err)
	}
}

func TestNewAIHandlerRejectsNonAISpec(t *testing.T) {
	spec := aiSpec()
	spec.Spec.Implementation.Adapter = ""
	if _, err := function.NewAIHandler(&spec, &function.FakeAIClient{}); err == nil {
		t.Fatal("expected error for non-ai adapter")
	}
}
