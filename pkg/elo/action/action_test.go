package action

import (
	"errors"
	"fmt"
	"testing"

	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/pkg/elo/store"
)

func snapshotWithAction() *ontology.Snapshot {
	cust := ontology.ObjectType{}
	cust.Kind = ontology.KindObjectType
	cust.Metadata.Name = "Customer"
	cust.Spec.PrimaryKey = "id"
	cust.Spec.Properties = []ontology.Property{
		{Name: "id", Type: "string"},
		{Name: "tier", Type: "enum", Values: []string{"free", "pro", "enterprise"}, EditPolicy: "user_wins"},
		{Name: "last_order_at", Type: "timestamp", EditPolicy: "user_wins"},
	}
	upgrade := ontology.ActionType{}
	upgrade.Kind = ontology.KindActionType
	upgrade.Metadata.Name = "upgrade_tier"
	upgrade.Spec.Target = "Customer"
	upgrade.Spec.Inputs = []ontology.ActionInput{{Name: "tier", Type: "string"}}
	upgrade.Spec.Preconditions = []string{"current.tier != input.tier"}
	upgrade.Spec.Writes = []string{"tier"}
	upgrade.Spec.SideEffects = []ontology.SideEffect{{Webhook: "billing.on_tier_change"}, {Audit: true}}

	return &ontology.Snapshot{
		Name: "test", Version: "1.0.0",
		ObjectTypes: []ontology.ObjectType{cust},
		ActionTypes: []ontology.ActionType{upgrade},
	}
}

type recordingSink struct{ webhooks []string }

func (r *recordingSink) Webhook(name string, _ map[string]any) error {
	r.webhooks = append(r.webhooks, name)
	return nil
}
func (r *recordingSink) Notify(string, map[string]any) error { return nil }

type testHooks struct {
	preErr  error
	postErr error
	postRan bool
}

func (h *testHooks) RunPre(string, HookContext) error { return h.preErr }
func (h *testHooks) RunPost(_ string, ctx HookContext) error {
	h.postRan = true
	if h.postErr != nil {
		return h.postErr
	}
	// post-action hooks see the action's writes inside the transaction
	row, err := ctx.Tx.Get("Customer", "c1", store.System)
	if err != nil {
		return err
	}
	if row["tier"] != "pro" {
		return fmt.Errorf("post hook does not see staged write: %v", row["tier"])
	}
	return nil
}

func seedCustomer(t *testing.T, s *store.MemStore) {
	t.Helper()
	err := s.Upsert("Customer", "c1", store.Row{"id": "c1", "tier": "free"}, store.SourcePipeline, store.System)
	if err != nil {
		t.Fatal(err)
	}
}

func TestActionHappyPath(t *testing.T) {
	s := store.NewMemStore(snapshotWithAction())
	seedCustomer(t, s)
	sink := &recordingSink{}
	hooks := &testHooks{}
	var completed []Result
	e := &Engine{Store: s, Hooks: hooks, SideEffects: sink,
		OnCompleted: []Completion{func(r Result) { completed = append(completed, r) }}}

	res, err := e.Execute(Call{Action: "upgrade_tier", ObjectID: "c1",
		Params: map[string]any{"tier": "pro"}, Actor: store.System})
	if err != nil {
		t.Fatal(err)
	}
	if res.Writes["tier"] != "pro" {
		t.Errorf("writes = %v", res.Writes)
	}
	if !hooks.postRan {
		t.Error("post-action hook did not run")
	}
	if len(sink.webhooks) != 1 || sink.webhooks[0] != "billing.on_tier_change" {
		t.Errorf("webhooks = %v", sink.webhooks)
	}
	if len(completed) != 1 {
		t.Error("completion callback missing")
	}

	row, _ := s.Get("Customer", "c1", store.System)
	if row["tier"] != "pro" {
		t.Errorf("tier = %v", row["tier"])
	}
	// the action write is a user edit — it survives a pipeline re-sync
	_ = s.Upsert("Customer", "c1", store.Row{"tier": "free"}, store.SourcePipeline, store.System)
	row, _ = s.Get("Customer", "c1", store.System)
	if row["tier"] != "pro" {
		t.Errorf("action write lost to pipeline re-sync: %v", row["tier"])
	}

	// audit captured the action with intent
	var found bool
	for _, a := range s.Audit("Customer", "c1") {
		if a.Operation == "action" && a.ActionName == "upgrade_tier" {
			found = true
		}
	}
	if !found {
		t.Error("no action audit entry")
	}
}

func TestActionPreconditionBlocks(t *testing.T) {
	s := store.NewMemStore(snapshotWithAction())
	seedCustomer(t, s)
	e := &Engine{Store: s}
	_, err := e.Execute(Call{Action: "upgrade_tier", ObjectID: "c1",
		Params: map[string]any{"tier": "free"}, Actor: store.System}) // same tier
	var abort Abort
	if !errors.As(err, &abort) || abort.Code != "PRECONDITION_FAILED" {
		t.Fatalf("expected PRECONDITION_FAILED, got %v", err)
	}
}

func TestPostHookRollsBack(t *testing.T) {
	s := store.NewMemStore(snapshotWithAction())
	seedCustomer(t, s)
	var events int
	s.Subscribe(func(store.Event) { events++ })
	hooks := &testHooks{postErr: errors.New("audit table unavailable")}
	e := &Engine{Store: s, Hooks: hooks}

	_, err := e.Execute(Call{Action: "upgrade_tier", ObjectID: "c1",
		Params: map[string]any{"tier": "pro"}, Actor: store.System})
	if err == nil {
		t.Fatal("expected rollback error")
	}
	row, _ := s.Get("Customer", "c1", store.System)
	if row["tier"] != "free" {
		t.Errorf("write survived a failed post-action hook: %v", row["tier"])
	}
	if events != 0 {
		t.Errorf("rolled-back transaction emitted %d events", events)
	}
}

func TestPreHookAborts(t *testing.T) {
	s := store.NewMemStore(snapshotWithAction())
	seedCustomer(t, s)
	hooks := &testHooks{preErr: Abort{Code: "INVALID_TIER", Message: "tier not allowed"}}
	e := &Engine{Store: s, Hooks: hooks}
	_, err := e.Execute(Call{Action: "upgrade_tier", ObjectID: "c1",
		Params: map[string]any{"tier": "pro"}, Actor: store.System})
	var abort Abort
	if !errors.As(err, &abort) || abort.Code != "INVALID_TIER" {
		t.Fatalf("expected INVALID_TIER abort, got %v", err)
	}
	if hooks.postRan {
		t.Error("post hook ran after pre-hook abort")
	}
}
