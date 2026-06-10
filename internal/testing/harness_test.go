package testing_test

import (
	"context"
	"errors"
	"testing"

	"github.com/fab-oss/foundry/internal/function"
	"github.com/fab-oss/foundry/internal/hook"
	"github.com/fab-oss/foundry/internal/ontology"
	fabtesting "github.com/fab-oss/foundry/internal/testing"
)

func TestMockOSDKSeedAndGet(t *testing.T) {
	m := fabtesting.NewMockOSDK()
	m.Seed("Vessel", []map[string]any{
		{"id": "v1", "mmsi": "123", "flag_state": "NO"},
	})
	row, err := m.Get(context.Background(), "Vessel", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if row["mmsi"] != "123" {
		t.Errorf("got %v", row)
	}
}

func TestMockOSDKWriteRecording(t *testing.T) {
	m := fabtesting.NewMockOSDK()
	if err := m.Update(context.Background(), "Vessel", "v1", map[string]any{"risk_score": 80}); err != nil {
		t.Fatal(err)
	}
	w := m.Writes()
	if len(w) != 1 || w[0].ID != "v1" || w[0].Patch["risk_score"] != 80 {
		t.Errorf("writes: %+v", w)
	}
}

func TestHookHarnessRunsPreActionHandler(t *testing.T) {
	abort := &hook.Abort{ErrorCode: "INVALID", Message: "bad"}
	handler := hook.PreActionHandler(func(_ context.Context, hctx hook.PreActionContext) error {
		if hctx.ActionParams["mmsi"] == "bad" {
			return abort
		}
		return nil
	})
	h := fabtesting.HookHarness{Type: hook.PreAction, OSDK: fabtesting.NewMockOSDK(), Handler: handler}

	if err := h.RunPreAction(context.Background(), map[string]any{"mmsi": "good"}); err != nil {
		t.Errorf("good mmsi should pass, got %v", err)
	}
	err := h.RunPreAction(context.Background(), map[string]any{"mmsi": "bad"})
	if !errors.Is(err, abort) && !hook.IsAbort(err) {
		t.Errorf("bad mmsi should Abort, got %v", err)
	}
}

func TestFunctionHarnessFlagsMissingDeclaredOutput(t *testing.T) {
	spec := &ontology.Function{
		Header: ontology.Header{APIVersion: "fab/v1", Kind: ontology.KindFunction, Metadata: ontology.Metadata{Name: "calc"}},
		Spec: ontology.FunctionSpec{
			Output: ontology.FunctionIO{Writes: []ontology.FunctionWrite{
				{ObjectType: "Vessel", Property: "risk_score"},
				{ObjectType: "Vessel", Property: "risk_reason"},
			}},
		},
	}
	// Handler omits risk_reason.
	h := function.HandlerFunc(func(_ context.Context, _ function.FunctionContext, _ function.ScopedOSDK) (map[string]any, error) {
		return map[string]any{"risk_score": 80}, nil
	})
	hh := fabtesting.FunctionHarness{Spec: spec, Handler: h, OSDK: fabtesting.NewMockOSDK()}
	if _, err := hh.Run(context.Background(), function.FunctionContext{}); err == nil {
		t.Fatal("expected harness to flag missing risk_reason")
	}
}
