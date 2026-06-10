package hook_test

import (
	"context"
	"errors"
	"testing"

	"github.com/fab-oss/foundry/internal/hook"
)

func TestPreActionAbortStopsExecution(t *testing.T) {
	r := hook.NewRegistry()
	called := []string{}
	r.Register(hook.Registration{
		Type: hook.PreAction, Layer: "meta-core", Action: "Track",
		PreAction: func(_ context.Context, _ hook.PreActionContext) error {
			called = append(called, "core")
			return nil
		},
	})
	r.Register(hook.Registration{
		Type: hook.PreAction, Layer: "meta-marine", Action: "Track",
		PreAction: func(_ context.Context, _ hook.PreActionContext) error {
			called = append(called, "marine")
			return &hook.Abort{ErrorCode: "BAD", Message: "no"}
		},
	})
	r.Register(hook.Registration{
		Type: hook.PreAction, Layer: "your-app", Action: "Track",
		PreAction: func(_ context.Context, _ hook.PreActionContext) error {
			called = append(called, "your-app")
			return nil
		},
	})
	order := hook.LayerOrder{"meta-core": 0, "meta-marine": 1, "your-app": 2}
	err := hook.DispatchPreAction(context.Background(), r, "Track", order, hook.PreActionContext{})
	if !hook.IsAbort(err) {
		t.Fatalf("expected Abort, got %v", err)
	}
	if got := called; len(got) != 2 || got[0] != "core" || got[1] != "marine" {
		t.Errorf("execution order wrong: %v", got)
	}
}

func TestPostActionErrorPropagates(t *testing.T) {
	r := hook.NewRegistry()
	r.Register(hook.Registration{
		Type: hook.PostAction, Layer: "meta-marine", Action: "Track",
		PostAction: func(_ context.Context, _ hook.PostActionContext) error {
			return errors.New("audit broke")
		},
	})
	err := hook.DispatchPostAction(context.Background(), r, "Track", hook.LayerOrder{"meta-marine": 0}, hook.PostActionContext{})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestObjectUpdatedRespectsPropertyFilter(t *testing.T) {
	r := hook.NewRegistry()
	called := 0
	r.Register(hook.Registration{
		Type: hook.OnObjectUpdated, Layer: "meta-marine", ObjectType: "Port",
		Properties: []string{"sanctions_status"},
		ObjectUpdated: func(_ context.Context, _ hook.ObjectUpdatedContext) error {
			called++
			return nil
		},
	})
	// changed only "name" → handler should NOT fire
	if errs := hook.DispatchObjectUpdated(context.Background(), r, hook.LayerOrder{"meta-marine": 0}, hook.ObjectUpdatedContext{
		ObjectType: "Port", ObjectID: "p1",
		ChangedProperties: map[string]hook.Change{"name": {Old: "Old", New: "New"}},
	}); len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if called != 0 {
		t.Errorf("handler fired despite property filter mismatch")
	}
	// changed "sanctions_status" → handler fires
	if errs := hook.DispatchObjectUpdated(context.Background(), r, hook.LayerOrder{"meta-marine": 0}, hook.ObjectUpdatedContext{
		ObjectType: "Port", ObjectID: "p1",
		ChangedProperties: map[string]hook.Change{"sanctions_status": {Old: "clean", New: "sanctioned"}},
	}); len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if called != 1 {
		t.Errorf("handler did not fire on matching property")
	}
}

func TestLayerTopologicalOrderingFiresFoundationFirst(t *testing.T) {
	r := hook.NewRegistry()
	got := []string{}
	for _, layer := range []string{"your-app", "meta-marine", "meta-elo"} { // intentionally out of order
		l := layer
		r.Register(hook.Registration{
			Type: hook.PreAction, Layer: l, Action: "X",
			PreAction: func(_ context.Context, _ hook.PreActionContext) error {
				got = append(got, l)
				return nil
			},
		})
	}
	order := hook.LayerOrder{"meta-elo": 0, "meta-marine": 1, "your-app": 2}
	if err := hook.DispatchPreAction(context.Background(), r, "X", order, hook.PreActionContext{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"meta-elo", "meta-marine", "your-app"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("dispatch order: got %v want %v", got, want)
			break
		}
	}
}
