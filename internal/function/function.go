// Package function implements the derived-state computation primitive from
// .claude/plans/genesis/elo_functions.md.
//
// A Function declares its inputs (reads from specific ObjectTypes/properties),
// its outputs (writes to specific properties via editPolicy: function_wins),
// and its trigger (on_object_updated, schedule, on_event, on_demand). The
// runtime fires it asynchronously after the triggering write commits, runs
// the implementation with a scoped OSDK, and writes the returned dict to
// the declared output properties.
//
// This package contains:
//   - The Handler interface and FunctionContext.
//   - Registry where Functions register themselves at init().
//   - Worker.Run, the loop that consumes update events and dispatches.
//   - Cycle detection — see DetectCycles.
package function

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/fab-oss/foundry/internal/ontology"
)

// FunctionContext is what a Handler receives at execution time.
//
// ObjectID is the row that triggered the function (or the empty string for
// schedule/on_demand triggers). ObjectType names the triggering object's type
// — AI functions need it to fetch and render the trigger object
// (elo_functions.md §5). ChangedProperties carries the diff for
// on_object_updated triggers; nil otherwise.
type FunctionContext struct {
	ObjectID          string
	ObjectType        string
	ChangedProperties map[string]any
	Trigger           string // "on_object_updated" | "on_action_completed" | "on_event" | "schedule" | "on_demand"
}

// ScopedOSDK is the read surface a function gets — limited at runtime to
// exactly what the function declared in input.reads (elo_functions.md §10).
//
// Production runtimes wrap the real OSDK with a scope guard; here we
// expose a simple Get + GetViaLink so the engine and tests share the
// contract without depending on the as-yet-unwritten OSDK package.
type ScopedOSDK interface {
	Get(ctx context.Context, objectType, id string) (map[string]any, error)
	GetViaLink(ctx context.Context, sourceType, id, link string) (map[string]any, error)
}

// Handler is a function implementation. It returns a dict whose keys must
// match the declared output property names; the engine's runtime validates
// this against the registered Function spec.
type Handler interface {
	Execute(ctx context.Context, fctx FunctionContext, osdk ScopedOSDK) (map[string]any, error)
}

// HandlerFunc adapts a function literal to Handler.
type HandlerFunc func(ctx context.Context, fctx FunctionContext, osdk ScopedOSDK) (map[string]any, error)

// Execute implements Handler.
func (f HandlerFunc) Execute(ctx context.Context, fctx FunctionContext, osdk ScopedOSDK) (map[string]any, error) {
	return f(ctx, fctx, osdk)
}

// Registry maps function name → (Function spec, Handler).
//
// Registration happens at init() time per layer package. The Worker consumes
// trigger events and dispatches via this registry.
type Registry struct {
	mu       sync.RWMutex
	handlers map[string]registered
}

type registered struct {
	Spec    *ontology.Function
	Handler Handler
}

// NewRegistry returns an empty Registry.
func NewRegistry() *Registry {
	return &Registry{handlers: map[string]registered{}}
}

// Register binds a Function spec to its Handler implementation.
//
// Production code calls this from init(); tests build Registry instances
// directly to scope state per case.
func (r *Registry) Register(spec *ontology.Function, h Handler) error {
	if spec == nil {
		return fmt.Errorf("function: spec is nil")
	}
	if h == nil {
		return fmt.Errorf("function: handler is nil")
	}
	name := spec.Metadata.Name
	if expr := spec.Spec.Trigger.Schedule; expr != "" {
		if _, err := ParseCron(expr); err != nil {
			return fmt.Errorf("function %s: invalid schedule: %w", name, err)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.handlers[name]; ok {
		return fmt.Errorf("function: duplicate registration for %q", name)
	}
	r.handlers[name] = registered{Spec: spec, Handler: h}
	return nil
}

// LookupOnUpdate returns every Function whose trigger.on_object_updated
// matches (objectType, changedProperties).
func (r *Registry) LookupOnUpdate(objectType string, changed map[string]any) []*ontology.Function {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []*ontology.Function
	for _, reg := range r.handlers {
		for _, t := range reg.Spec.Spec.Trigger.OnObjectUpdated {
			if t.ObjectType != objectType {
				continue
			}
			if !propertiesIntersect(t.Properties, changed) {
				continue
			}
			out = append(out, reg.Spec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}

// LookupOnAction returns every Function whose trigger.on_action_completed
// matches (layer, action) — elo_functions.md §3.
func (r *Registry) LookupOnAction(layer, action string) []*ontology.Function {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []*ontology.Function
	for _, reg := range r.handlers {
		for _, t := range reg.Spec.Spec.Trigger.OnActionCompleted {
			if t.Layer == layer && t.Action == action {
				out = append(out, reg.Spec)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}

// LookupOnEvent returns every Function triggered by the domain event
// (layer, event).
func (r *Registry) LookupOnEvent(layer, event string) []*ontology.Function {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []*ontology.Function
	for _, reg := range r.handlers {
		for _, t := range reg.Spec.Spec.Trigger.OnEvent {
			if t.Layer == layer && t.Event == event {
				out = append(out, reg.Spec)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}

// ScheduledAt returns every Function whose cron schedule matches t. Specs with
// unparseable cron expressions never match — Register validates them, so this
// only guards specs registered before validation existed.
func (r *Registry) ScheduledAt(t time.Time) []*ontology.Function {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []*ontology.Function
	for _, reg := range r.handlers {
		expr := reg.Spec.Spec.Trigger.Schedule
		if expr == "" {
			continue
		}
		sched, err := ParseCron(expr)
		if err != nil {
			continue
		}
		if sched.Matches(t) {
			out = append(out, reg.Spec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Metadata.Name < out[j].Metadata.Name })
	return out
}

// Lookup returns the registered (spec, handler) for name.
func (r *Registry) Lookup(name string) (*ontology.Function, Handler, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	reg, ok := r.handlers[name]
	if !ok {
		return nil, nil, false
	}
	return reg.Spec, reg.Handler, true
}

func propertiesIntersect(filter []string, changed map[string]any) bool {
	if len(filter) == 0 {
		return true
	}
	for _, p := range filter {
		if _, ok := changed[p]; ok {
			return true
		}
	}
	return false
}

// Run executes one Function and validates that the returned dict matches the
// declared output property names. Used by Worker and `fab task run`.
//
// The validation enforces elo_functions.md §4: undeclared keys raise an
// error. We use the strict variant so authors notice typos at runtime.
func Run(ctx context.Context, spec *ontology.Function, h Handler, fctx FunctionContext, osdk ScopedOSDK) (map[string]any, error) {
	out, err := h.Execute(ctx, fctx, osdk)
	if err != nil {
		return nil, err
	}
	declared := map[string]bool{}
	for _, w := range spec.Spec.Output.Writes {
		declared[w.Property] = true
	}
	for k := range out {
		if !declared[k] {
			return nil, fmt.Errorf("function %s: undeclared output key %q", spec.Metadata.Name, k)
		}
	}
	return out, nil
}
