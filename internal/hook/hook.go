// Package hook implements the four hook types described in
// .claude/plans/genesis/elo_hooks.md (pre-action, post-action,
// on-object-updated, on-event).
//
// Synchronous hooks (pre/post-action) participate in the action's transaction
// and may abort it (pre-action) or roll it back on error (post-action). Async
// hooks (on-object-updated, on-event) run out of band: failures are retried
// and never roll back the triggering write.
//
// Implementations register themselves into a process-local Registry. The
// runtime dispatches to the right hook based on the trigger kind, ordered by
// the layer dependency graph from internal/layer.
package hook

import (
	"context"
	"fmt"
	"sync"
)

// HookType is one of the four hook kinds the doc enumerates.
type HookType string

const (
	PreAction       HookType = "pre-action"
	PostAction      HookType = "post-action"
	OnObjectUpdated HookType = "on-object-updated"
	OnEvent         HookType = "on-event"
)

// PreActionContext is what a pre-action handler receives. The OSDK is
// read-only — pre-action hooks may inspect state but not write.
type PreActionContext struct {
	ActionParams map[string]any
	Actor        Actor
	OSDK         ReadOnlyOSDK
}

// PostActionContext is what a post-action handler receives. The OSDK can
// write because post-action hooks share the action's transaction.
type PostActionContext struct {
	ActionParams map[string]any
	ActionResult map[string]any
	Actor        Actor
	OSDK         OSDK
	CommittedAt  int64 // unix nanos
}

// ObjectUpdatedContext is what an on-object-updated handler receives.
//
// ChangedProperties carries the diff: { property: { old, new } }. Async, so
// failures are retried and do not roll back the triggering write.
type ObjectUpdatedContext struct {
	ObjectType        string
	ObjectID          string
	ChangedProperties map[string]Change
	OSDK              OSDK
}

// EventContext is what an on-event handler receives.
type EventContext struct {
	Event   string
	Payload map[string]any
	OSDK    OSDK
}

// Change is one property delta.
type Change struct {
	Old any
	New any
}

// Actor identifies the caller making an action. Concrete shape comes from
// meta-auth; the hook contract only needs an ID for audit trails.
type Actor struct {
	ID    string
	Roles []string
}

// ReadOnlyOSDK is the subset of OSDK methods pre-action hooks may use.
//
// We deliberately keep this surface narrow — the doc states pre-action hooks
// are read-only. A type-system-enforced restriction is more reliable than a
// runtime check.
type ReadOnlyOSDK interface {
	Get(ctx context.Context, objectType, id string) (map[string]any, error)
}

// OSDK is the read/write surface used by post-action and async hooks.
type OSDK interface {
	ReadOnlyOSDK
	Update(ctx context.Context, objectType, id string, patch map[string]any) error
	Create(ctx context.Context, objectType string, row map[string]any) (string, error)
}

// Abort is the structured error a pre-action hook returns to cancel the action.
//
// elo_hooks.md §7 distinguishes Abort from any other exception — Abort is a
// validation rejection (returned to the caller); any other error is treated
// as an internal failure.
type Abort struct {
	ErrorCode string
	Message   string
}

func (a *Abort) Error() string {
	if a == nil {
		return "<nil hook abort>"
	}
	return fmt.Sprintf("%s: %s", a.ErrorCode, a.Message)
}

// IsAbort reports whether err is a hook Abort.
func IsAbort(err error) bool { _, ok := err.(*Abort); return ok }

// PreActionHandler is what a pre-action hook implementation looks like.
type PreActionHandler func(ctx context.Context, hctx PreActionContext) error

// PostActionHandler runs after a committed action.
type PostActionHandler func(ctx context.Context, hctx PostActionContext) error

// ObjectUpdatedHandler runs when an object is written.
type ObjectUpdatedHandler func(ctx context.Context, hctx ObjectUpdatedContext) error

// EventHandler runs when a domain event fires.
type EventHandler func(ctx context.Context, hctx EventContext) error

// Registration carries one registered handler.
//
// Layer is recorded so the runtime can dispatch in topological order
// (foundation layers first per elo_hooks.md §6). Order is the within-layer
// declaration order from layer.yaml.
type Registration struct {
	Name          string // metadata.name from the YAML declaration
	Type          HookType
	Layer         string
	Order         int
	Action        string // for pre/post-action
	ObjectType    string // for on-object-updated
	Properties    []string
	Event         string // for on-event
	PreAction     PreActionHandler
	PostAction    PostActionHandler
	ObjectUpdated ObjectUpdatedHandler
	OnEvent       EventHandler
	OnAbort       *Abort // pre-action hook's structured error template
}

// Registry stores hook registrations per kind. The runtime consults it to
// dispatch hooks in the right order.
type Registry struct {
	mu     sync.RWMutex
	hooks  []Registration
	nextID int
}

// NewRegistry returns an empty Registry.
func NewRegistry() *Registry { return &Registry{} }

// Register adds r to the registry. Order is preserved within a single layer.
func (r *Registry) Register(reg Registration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	if reg.Order == 0 {
		reg.Order = r.nextID
	}
	r.hooks = append(r.hooks, reg)
}

// PreActionFor returns the pre-action handlers registered for action, in the
// order they should fire (caller orders by layer topology).
func (r *Registry) PreActionFor(action string) []Registration {
	return r.filter(func(h Registration) bool { return h.Type == PreAction && h.Action == action })
}

// PostActionFor returns the post-action handlers for action.
func (r *Registry) PostActionFor(action string) []Registration {
	return r.filter(func(h Registration) bool { return h.Type == PostAction && h.Action == action })
}

// ObjectUpdatedFor returns the on-object-updated handlers for objectType.
// Property filtering is the caller's responsibility because the runtime needs
// the changed-properties diff to apply Properties[] gates.
func (r *Registry) ObjectUpdatedFor(objectType string) []Registration {
	return r.filter(func(h Registration) bool { return h.Type == OnObjectUpdated && h.ObjectType == objectType })
}

// OnEventFor returns the on-event handlers for event.
func (r *Registry) OnEventFor(event string) []Registration {
	return r.filter(func(h Registration) bool { return h.Type == OnEvent && h.Event == event })
}

func (r *Registry) filter(pred func(Registration) bool) []Registration {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Registration
	for _, h := range r.hooks {
		if pred(h) {
			out = append(out, h)
		}
	}
	return out
}
