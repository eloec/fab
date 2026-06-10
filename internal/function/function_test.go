package function_test

import (
	"context"
	"testing"

	"github.com/fab-oss/foundry/internal/function"
	"github.com/fab-oss/foundry/internal/ontology"
)

func mkFn(name, objType string, triggers []string, writes []ontology.FunctionWrite) ontology.Function {
	return ontology.Function{
		Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindFunction, Metadata: ontology.Metadata{Name: name}},
		Spec: ontology.FunctionSpec{
			Trigger: ontology.FunctionTrigger{
				OnObjectUpdated: []ontology.TriggerObjectUpdate{{ObjectType: objType, Properties: triggers}},
			},
			Output: ontology.FunctionIO{Writes: writes},
		},
	}
}

func TestRegistryDispatchesByTriggerAndPropertyFilter(t *testing.T) {
	r := function.NewRegistry()
	spec := mkFn("calc_risk", "Vessel", []string{"flag_state"},
		[]ontology.FunctionWrite{{ObjectType: "Vessel", Property: "risk_score"}})
	if err := r.Register(&spec, function.HandlerFunc(func(_ context.Context, _ function.FunctionContext, _ function.ScopedOSDK) (map[string]any, error) {
		return map[string]any{"risk_score": 50}, nil
	})); err != nil {
		t.Fatal(err)
	}
	// Property change matches → function found
	got := r.LookupOnUpdate("Vessel", map[string]any{"flag_state": "IR"})
	if len(got) != 1 || got[0].Metadata.Name != "calc_risk" {
		t.Fatalf("expected calc_risk; got %v", got)
	}
	// Property change does not match → function not found
	got = r.LookupOnUpdate("Vessel", map[string]any{"name": "Foo"})
	if len(got) != 0 {
		t.Errorf("expected no matches for unrelated property change; got %v", got)
	}
}

func TestRunRejectsUndeclaredOutputKeys(t *testing.T) {
	spec := mkFn("calc_risk", "Vessel", nil,
		[]ontology.FunctionWrite{{ObjectType: "Vessel", Property: "risk_score"}})
	h := function.HandlerFunc(func(_ context.Context, _ function.FunctionContext, _ function.ScopedOSDK) (map[string]any, error) {
		return map[string]any{"risk_score": 50, "extra": "nope"}, nil
	})
	if _, err := function.Run(context.Background(), &spec, h, function.FunctionContext{}, nil); err == nil {
		t.Fatal("expected error for undeclared output key")
	}
}

func TestDetectCyclesFindsTwoNodeCycle(t *testing.T) {
	a := mkFn("A", "Vessel",
		[]string{"propB"}, // A triggers on Vessel.propB changes
		[]ontology.FunctionWrite{{ObjectType: "Vessel", Property: "propA"}}, // A writes Vessel.propA
	)
	b := mkFn("B", "Vessel",
		[]string{"propA"}, // B triggers on Vessel.propA changes
		[]ontology.FunctionWrite{{ObjectType: "Vessel", Property: "propB"}}, // B writes Vessel.propB
	)
	if err := function.DetectCycles([]ontology.Function{a, b}); err == nil {
		t.Fatal("expected cycle to be detected")
	}
}

func TestDetectCyclesPassesAcyclicChain(t *testing.T) {
	a := mkFn("A", "Vessel", []string{"raw"},
		[]ontology.FunctionWrite{{ObjectType: "Vessel", Property: "computed_a"}})
	b := mkFn("B", "Vessel", []string{"computed_a"},
		[]ontology.FunctionWrite{{ObjectType: "Vessel", Property: "computed_b"}})
	if err := function.DetectCycles([]ontology.Function{a, b}); err != nil {
		t.Errorf("expected acyclic chain to pass, got %v", err)
	}
}
