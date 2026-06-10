package function_test

import (
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/function"
	"github.com/fab-oss/foundry/internal/ontology"
)

func objWith(name string, props ...ontology.Property) ontology.ObjectType {
	return ontology.ObjectType{
		Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindObjectType, Metadata: ontology.Metadata{Name: name}},
		Spec:   ontology.ObjectTypeSpec{PrimaryKey: "id", Properties: props},
	}
}

func TestValidateFunctionWins(t *testing.T) {
	writer := func(fn, objType, prop string) ontology.Function {
		return mkFn(fn, objType, nil, []ontology.FunctionWrite{{ObjectType: objType, Property: prop, EditPolicy: "function_wins"}})
	}
	cases := []struct {
		name    string
		fns     []ontology.Function
		objects []ontology.ObjectType
		wantSub string // empty → expect nil error
	}{
		{
			name:    "consistent snapshot passes",
			fns:     []ontology.Function{writer("calc_risk", "Vessel", "risk_score")},
			objects: []ontology.ObjectType{objWith("Vessel", ontology.Property{Name: "risk_score", Type: "float", EditPolicy: "function_wins"})},
		},
		{
			name:    "function_wins property with no owner fails",
			fns:     nil,
			objects: []ontology.ObjectType{objWith("Vessel", ontology.Property{Name: "risk_score", Type: "float", EditPolicy: "function_wins"})},
			wantSub: "Vessel.risk_score is function_wins but no function declares it",
		},
		{
			name: "two functions claiming one property fails",
			fns: []ontology.Function{
				writer("calc_a", "Vessel", "risk_score"),
				writer("calc_b", "Vessel", "risk_score"),
			},
			objects: []ontology.ObjectType{objWith("Vessel", ontology.Property{Name: "risk_score", Type: "float", EditPolicy: "function_wins"})},
			wantSub: "Vessel.risk_score is claimed by multiple functions: calc_a, calc_b",
		},
		{
			name:    "non function_wins properties are ignored",
			fns:     nil,
			objects: []ontology.ObjectType{objWith("Vessel", ontology.Property{Name: "name", Type: "string", EditPolicy: "user_wins"})},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := function.ValidateFunctionWins(c.fns, c.objects)
			if c.wantSub == "" {
				if err != nil {
					t.Fatalf("want nil, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantSub) {
				t.Errorf("want error containing %q, got %v", c.wantSub, err)
			}
		})
	}
}

func TestValidateFunctionWinsListsEveryProblem(t *testing.T) {
	fns := []ontology.Function{
		mkFn("a", "Vessel", nil, []ontology.FunctionWrite{{ObjectType: "Vessel", Property: "p1"}}),
		mkFn("b", "Vessel", nil, []ontology.FunctionWrite{{ObjectType: "Vessel", Property: "p1"}}),
	}
	objects := []ontology.ObjectType{objWith("Vessel",
		ontology.Property{Name: "p1", Type: "float", EditPolicy: "function_wins"},
		ontology.Property{Name: "p2", Type: "float", EditPolicy: "function_wins"},
	)}
	err := function.ValidateFunctionWins(fns, objects)
	if err == nil {
		t.Fatal("expected error")
	}
	for _, sub := range []string{"Vessel.p1 is claimed by multiple", "Vessel.p2 is function_wins but no function"} {
		if !strings.Contains(err.Error(), sub) {
			t.Errorf("error %q missing %q", err.Error(), sub)
		}
	}
}
