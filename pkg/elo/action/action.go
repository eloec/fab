// Package action is the ELO action execution engine (elo_ontology.md §2,
// §15). Actions are the human/agent write interface to the ontology: a named
// business operation with preconditions, declared writes, and side effects.
//
// One action = one transaction:
//
//	preconditions (read-only)
//	pre-action hooks (read-only, can abort)
//	BEGIN
//	  action writes
//	  post-action hooks (read/write, same transaction)
//	COMMIT
//	post-commit events (async hooks + Functions fire on these)
package action

import (
	"fmt"

	"github.com/fab-oss/foundry/internal/ontology"
	"github.com/fab-oss/foundry/pkg/elo/expr"
	"github.com/fab-oss/foundry/pkg/elo/store"
)

// Call is one action invocation.
type Call struct {
	Action   string
	ObjectID string // target object; empty for create-style actions
	Params   map[string]any
	Actor    store.Actor
}

// Result reports what the action changed.
type Result struct {
	Action     string
	ObjectType string
	ObjectID   string
	Writes     map[string]any
}

// HookRunner is the integration point for the hook dispatcher
// (elo_hooks.md). RunPre fires before the transaction and may abort by
// returning an error; RunPost fires inside the transaction — its error rolls
// the whole action back.
type HookRunner interface {
	RunPre(action string, ctx HookContext) error
	RunPost(action string, ctx HookContext) error
}

// HookContext is what hooks receive from the engine.
type HookContext struct {
	Action  string
	Params  map[string]any
	Actor   store.Actor
	Current store.Row // pre-action state (nil for creates)
	Tx      *store.Tx // nil for pre-action hooks (read-only phase)
}

// SideEffectSink receives the declared side effects after commit
// (elo_ontology.md §4 — sideEffects are declarations; dispatch is here).
type SideEffectSink interface {
	Webhook(name string, payload map[string]any) error
	Notify(target string, payload map[string]any) error
}

// Completion is called after a successful commit. The Function worker
// subscribes its on_action_completed trigger through this.
type Completion func(Result)

// Engine executes actions against a store.
type Engine struct {
	Store       *store.MemStore
	Hooks       HookRunner     // optional
	SideEffects SideEffectSink // optional
	OnCompleted []Completion
}

// Abort is a precondition or hook rejection — a user-facing, expected error.
type Abort struct {
	Code    string
	Message string
}

func (a Abort) Error() string { return fmt.Sprintf("%s: %s", a.Code, a.Message) }

// Execute runs one action through the full lifecycle.
func (e *Engine) Execute(call Call) (*Result, error) {
	snap := e.Store.Snapshot()
	var spec *ontology.ActionType
	for i := range snap.ActionTypes {
		if snap.ActionTypes[i].Metadata.Name == call.Action {
			spec = &snap.ActionTypes[i]
		}
	}
	if spec == nil {
		return nil, fmt.Errorf("action: unknown action %q", call.Action)
	}
	targetType := spec.Spec.Target

	// Load current state through the caller's permission scope: an object the
	// actor cannot see cannot be acted on (not found = denied, §17).
	var current store.Row
	if call.ObjectID != "" {
		row, err := e.Store.Get(targetType, call.ObjectID, call.Actor)
		if err != nil {
			return nil, err
		}
		current = row
	}

	// AccessPolicy action_rules (elo_ontology.md §17).
	if err := e.Store.CheckActionRule(targetType, call.Action, call.Actor, current); err != nil {
		return nil, err
	}

	// Preconditions — evaluated before anything writes (elo_ontology.md §15).
	env := expr.Env{
		"current": map[string]any(current),
		"input":   call.Params,
		"actor":   actorEnv(call.Actor),
	}
	for _, pre := range spec.Spec.Preconditions {
		ok, err := expr.Eval(pre, env)
		if err != nil {
			return nil, fmt.Errorf("action %s: precondition %q: %w", call.Action, pre, err)
		}
		if !ok {
			return nil, Abort{Code: "PRECONDITION_FAILED", Message: fmt.Sprintf("precondition not met: %s", pre)}
		}
	}

	// Pre-action hooks — read-only, can abort (elo_hooks.md §2).
	if e.Hooks != nil {
		if err := e.Hooks.RunPre(call.Action, HookContext{
			Action: call.Action, Params: call.Params, Actor: call.Actor, Current: current,
		}); err != nil {
			return nil, err
		}
	}

	// BEGIN — stage the declared writes. Values come from the inputs whose
	// names match the declared writes; undeclared properties never move.
	tx := e.Store.Begin()
	writes := store.Row{}
	for _, prop := range spec.Spec.Writes {
		if v, ok := call.Params[prop]; ok {
			writes[prop] = v
		}
	}
	objectID := call.ObjectID
	if objectID == "" {
		if v, ok := call.Params["id"].(string); ok && v != "" {
			objectID = v
		} else {
			return nil, Abort{Code: "MISSING_TARGET", Message: "action requires an object id (param `id` or Call.ObjectID)"}
		}
	}
	if len(writes) > 0 {
		tx.Upsert(targetType, objectID, writes, store.SourceUser, call.Actor)
	}

	// Post-action hooks — read/write, same transaction. An error here rolls
	// back the action's writes (elo_hooks.md §7).
	if e.Hooks != nil {
		if err := e.Hooks.RunPost(call.Action, HookContext{
			Action: call.Action, Params: call.Params, Actor: call.Actor, Current: current, Tx: tx,
		}); err != nil {
			return nil, fmt.Errorf("action %s rolled back by post-action hook: %w", call.Action, err)
		}
	}

	// COMMIT.
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	// The action itself is audited with the human intent attached
	// (elo_ontology.md §13 — audit trail captures intent).
	e.Store.AppendAudit(store.AuditEntry{
		ObjectType: targetType, ObjectID: objectID, Operation: "action",
		ActorID: call.Actor.ID, ActorRoles: call.Actor.Roles, ActionName: call.Action,
		NewValue: map[string]any(writes),
	})

	// Side effects are dispatched after commit — they are not transactional
	// with the writes (elo_ontology.md §15: events are deferred post-commit).
	if e.SideEffects != nil {
		payload := map[string]any{"action": call.Action, "object_type": targetType, "object_id": objectID, "writes": map[string]any(writes)}
		for _, se := range spec.Spec.SideEffects {
			if se.Webhook != "" {
				if err := e.SideEffects.Webhook(se.Webhook, payload); err != nil {
					// Side-effect failure never undoes a committed action; it
					// is recorded for the observability pipeline.
					e.Store.AppendAudit(store.AuditEntry{
						ObjectType: targetType, ObjectID: objectID, Operation: "action",
						ActorID: call.Actor.ID, ActionName: call.Action,
						NewValue: map[string]any{"side_effect_error": err.Error(), "webhook": se.Webhook},
					})
				}
			}
			if se.Notify != "" {
				_ = e.SideEffects.Notify(se.Notify, payload)
			}
		}
	}

	res := &Result{Action: call.Action, ObjectType: targetType, ObjectID: objectID, Writes: writes}
	for _, f := range e.OnCompleted {
		f(*res)
	}
	return res, nil
}

func actorEnv(a store.Actor) map[string]any {
	env := map[string]any{"id": a.ID}
	for k, v := range a.Attrs {
		env[k] = v
	}
	return env
}
