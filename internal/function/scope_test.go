package function_test

import (
	"context"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/function"
	"github.com/fab-oss/foundry/internal/ontology"
)

// memOSDK is the unscoped read surface for tests: type → id → row, plus
// link → (sourceType/sourceID) → row.
type memOSDK struct {
	objects map[string]map[string]map[string]any
	links   map[string]map[string]map[string]any
}

func (m *memOSDK) Get(_ context.Context, objectType, id string) (map[string]any, error) {
	return m.objects[objectType][id], nil
}

func (m *memOSDK) GetViaLink(_ context.Context, sourceType, id, link string) (map[string]any, error) {
	return m.links[link][sourceType+"/"+id], nil
}

func specWithReads(name string, reads []ontology.FunctionRead) ontology.Function {
	return ontology.Function{
		Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindFunction, Metadata: ontology.Metadata{Name: name}},
		Spec:   ontology.FunctionSpec{Input: ontology.FunctionIO{Reads: reads}},
	}
}

func TestScopedOSDKEnforcement(t *testing.T) {
	inner := &memOSDK{
		objects: map[string]map[string]map[string]any{
			"Vessel": {"v1": {"name": "Aurora", "flag_state": "IR", "secret_owner": "hidden"}},
			"Port":   {"p1": {"country_code": "IR"}},
		},
		links: map[string]map[string]map[string]any{
			"vessel_last_port": {"Vessel/v1": {"country_code": "IR", "sanctions_status": "sanctioned", "internal_notes": "x"}},
		},
	}
	spec := specWithReads("calc_risk", []ontology.FunctionRead{
		{ObjectType: "Vessel", Properties: []string{"name", "flag_state"}},
		{ObjectType: "Port", ViaLink: "vessel_last_port", Properties: []string{"country_code", "sanctions_status"}},
	})
	osdk := function.NewScopedOSDK(&spec, inner)
	ctx := context.Background()

	t.Run("declared type is readable and projected", func(t *testing.T) {
		row, err := osdk.Get(ctx, "Vessel", "v1")
		if err != nil {
			t.Fatal(err)
		}
		if row["name"] != "Aurora" || row["flag_state"] != "IR" {
			t.Errorf("row: %v", row)
		}
		if _, leaked := row["secret_owner"]; leaked {
			t.Error("undeclared property leaked through scope")
		}
	})

	t.Run("undeclared type is rejected with typed error", func(t *testing.T) {
		_, err := osdk.Get(ctx, "Customer", "c1")
		if !function.IsScopeViolation(err) {
			t.Fatalf("want ScopeViolationError, got %v", err)
		}
		for _, sub := range []string{"calc_risk", "Customer"} {
			if !contains(err.Error(), sub) {
				t.Errorf("error %q should name %q", err.Error(), sub)
			}
		}
	})

	t.Run("declared link is readable and projected", func(t *testing.T) {
		row, err := osdk.GetViaLink(ctx, "Vessel", "v1", "vessel_last_port")
		if err != nil {
			t.Fatal(err)
		}
		if row["sanctions_status"] != "sanctioned" {
			t.Errorf("row: %v", row)
		}
		if _, leaked := row["internal_notes"]; leaked {
			t.Error("undeclared link property leaked through scope")
		}
	})

	t.Run("undeclared link is rejected", func(t *testing.T) {
		_, err := osdk.GetViaLink(ctx, "Vessel", "v1", "vessel_home_port")
		if !function.IsScopeViolation(err) {
			t.Fatalf("want ScopeViolationError, got %v", err)
		}
		if !contains(err.Error(), "vessel_home_port") {
			t.Errorf("error %q should name the link", err.Error())
		}
	})
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
