package hook_test

import (
	"context"
	"strings"
	"testing"

	"github.com/fab-oss/foundry/internal/hook"
	"github.com/fab-oss/foundry/internal/ontology"
)

func mkHook(name, layer, typ, entrypoint string, target ontology.HookTarget) ontology.Hook {
	return ontology.Hook{
		Header: ontology.Header{
			APIVersion: "fab/v1", Kind: ontology.KindHook,
			Metadata: ontology.Metadata{Name: name, Layer: layer},
		},
		Spec: ontology.HookSpec{
			Type:           typ,
			Target:         target,
			Implementation: ontology.FunctionImpl{Language: "go", Entrypoint: entrypoint},
		},
	}
}

func TestLoaderRegistersAllFourHookTypes(t *testing.T) {
	hooks := []ontology.Hook{
		mkHook("validate_mmsi", "meta-marine", "pre-action", "marine.validate_mmsi", ontology.HookTarget{Layer: "meta-marine", Action: "TrackVessel"}),
		mkHook("audit_track", "meta-marine", "post-action", "marine.audit_track", ontology.HookTarget{Layer: "meta-marine", Action: "TrackVessel"}),
		mkHook("sync_port_risk", "meta-marine", "on-object-updated", "marine.sync_port_risk", ontology.HookTarget{Layer: "meta-core", ObjectType: "Port", Properties: []string{"sanctions_status"}}),
		mkHook("init_voyage", "meta-marine", "on-event", "marine.init_voyage", ontology.HookTarget{Layer: "meta-marine", Event: "VoyageStarted"}),
	}
	hooks[0].Spec.OnAbort = &ontology.HookAbortSpec{ErrorCode: "INVALID_MMSI", Message: "MMSI must be exactly 9 digits"}
	impls := map[string]hook.HookFunc{
		"marine.validate_mmsi":  {PreAction: func(_ context.Context, _ hook.PreActionContext) error { return nil }},
		"marine.audit_track":    {PostAction: func(_ context.Context, _ hook.PostActionContext) error { return nil }},
		"marine.sync_port_risk": {ObjectUpdated: func(_ context.Context, _ hook.ObjectUpdatedContext) error { return nil }},
		"marine.init_voyage":    {OnEvent: func(_ context.Context, _ hook.EventContext) error { return nil }},
	}
	r := hook.NewRegistry()
	if err := (hook.Loader{Registry: r}).Load(hooks, impls); err != nil {
		t.Fatal(err)
	}
	pre := r.PreActionFor("TrackVessel")
	if len(pre) != 1 || pre[0].Name != "validate_mmsi" || pre[0].Layer != "meta-marine" {
		t.Errorf("pre-action registration: %+v", pre)
	}
	if pre[0].OnAbort == nil || pre[0].OnAbort.ErrorCode != "INVALID_MMSI" {
		t.Errorf("on_abort not mapped: %+v", pre[0].OnAbort)
	}
	if got := r.PostActionFor("TrackVessel"); len(got) != 1 || got[0].Name != "audit_track" {
		t.Errorf("post-action registration: %+v", got)
	}
	upd := r.ObjectUpdatedFor("Port")
	if len(upd) != 1 || upd[0].Name != "sync_port_risk" || len(upd[0].Properties) != 1 {
		t.Errorf("on-object-updated registration: %+v", upd)
	}
	if got := r.OnEventFor("VoyageStarted"); len(got) != 1 || got[0].Name != "init_voyage" {
		t.Errorf("on-event registration: %+v", got)
	}
}

func TestLoaderErrors(t *testing.T) {
	okImpl := map[string]hook.HookFunc{
		"marine.ok": {PreAction: func(_ context.Context, _ hook.PreActionContext) error { return nil }},
	}
	cases := []struct {
		name    string
		hooks   []ontology.Hook
		impls   map[string]hook.HookFunc
		wantSub string
	}{
		{
			name:    "unknown hook type",
			hooks:   []ontology.Hook{mkHook("h1", "l", "around-action", "marine.ok", ontology.HookTarget{Action: "X"})},
			impls:   okImpl,
			wantSub: `unknown hook type "around-action"`,
		},
		{
			name:    "missing implementation names entrypoint",
			hooks:   []ontology.Hook{mkHook("h1", "l", "pre-action", "marine.missing", ontology.HookTarget{Action: "X"})},
			impls:   okImpl,
			wantSub: `no implementation registered for entrypoint "marine.missing"`,
		},
		{
			name:    "implementation kind mismatch",
			hooks:   []ontology.Hook{mkHook("h1", "l", "post-action", "marine.ok", ontology.HookTarget{Action: "X"})},
			impls:   okImpl,
			wantSub: "does not provide a post-action handler",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := hook.NewRegistry()
			err := (hook.Loader{Registry: r}).Load(c.hooks, c.impls)
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), c.wantSub) {
				t.Errorf("error %q does not contain %q", err.Error(), c.wantSub)
			}
			// All-or-nothing: nothing registered on failure.
			if got := r.PreActionFor("X"); len(got) != 0 {
				t.Errorf("registry not empty after failed load: %+v", got)
			}
		})
	}
}

func TestLoaderCollectsEveryProblem(t *testing.T) {
	hooks := []ontology.Hook{
		mkHook("h1", "l", "pre-action", "ep.one", ontology.HookTarget{Action: "A"}),
		mkHook("h2", "l", "bogus", "ep.two", ontology.HookTarget{Action: "B"}),
	}
	err := (hook.Loader{Registry: hook.NewRegistry()}).Load(hooks, nil)
	if err == nil {
		t.Fatal("expected error")
	}
	for _, sub := range []string{"ep.one", "ep.two"} {
		if !strings.Contains(err.Error(), sub) {
			t.Errorf("error %q missing %q", err.Error(), sub)
		}
	}
}
